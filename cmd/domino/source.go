// SPDX-License-Identifier: GPL-3.0-only
package main

import (
	"bytes"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"gopkg.in/yaml.v3"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"
)

func token() (string, error) {
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return hex.EncodeToString(b), nil
}
func digest(data []byte) string { return fmt.Sprintf("%x", sha256.Sum256(data)) }
func canonical(value any) ([]byte, error) {
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(value); err != nil {
		return nil, err
	}
	return bytes.TrimSuffix(b.Bytes(), []byte("\n")), nil
}
func document(b []byte) (object, error) {
	if len(b) > 32<<20 {
		return nil, errors.New("profile exceeds size limit")
	}
	var result map[string]any
	if json.Valid(b) {
		decoder := json.NewDecoder(bytes.NewReader(b))
		decoder.UseNumber()
		if decoder.Decode(&result) != nil {
			return nil, errors.New("invalid JSON profile")
		}
	} else if yaml.Unmarshal(b, &result) != nil {
		return nil, errors.New("invalid YAML profile")
	}
	if result == nil {
		return nil, errors.New("empty profile")
	}
	return result, nil
}
func mapping(v any) map[string]any {
	if m, ok := v.(object); ok {
		return m
	}
	m, _ := v.(map[string]any)
	return m
}
func sequence(v any) []any { items, _ := v.([]any); return items }
func str(v any) string     { s, _ := v.(string); return s }
func localFile(root, name string) (string, error) {
	path, err := containedPath(root, name)
	if err != nil {
		return "", err
	}
	info, err := os.Stat(path)
	if err != nil {
		return "", err
	}
	if !info.Mode().IsRegular() || info.Size() > 256<<20 {
		return "", errors.New("invalid profile resource")
	}
	return path, nil
}
func download(raw string) ([]byte, http.Header, error) {
	return downloadVia(raw, "", 45*time.Second)
}
func downloadVia(raw, proxy string, timeout time.Duration) ([]byte, http.Header, error) {
	return downloadLimited(raw, proxy, timeout, 32<<20)
}
func downloadLimited(raw, proxy string, timeout time.Duration, limit int64) ([]byte, http.Header, error) {
	return downloadWithRoute(raw, downloadRoute{proxy: proxy}, timeout, limit)
}

type downloadRoute struct {
	proxy  string
	direct bool
}

// An empty proxy normally inherits HTTPS_PROXY. Only the first attempt
// against our public mirror should ignore the process proxy settings.
func mirrorRoutes(base, proxy string) []downloadRoute {
	normal := downloadRoute{proxy: proxy}
	if base != coreMirror {
		return []downloadRoute{normal}
	}
	direct := downloadRoute{direct: true}
	if proxy == "" {
		req, _ := http.NewRequest(http.MethodGet, coreMirror, nil)
		u, err := http.ProxyFromEnvironment(req)
		if err != nil || u == nil {
			return []downloadRoute{direct}
		}
	}
	return []downloadRoute{direct, normal}
}

func downloadWithRoute(raw string, route downloadRoute, timeout time.Duration, limit int64) ([]byte, http.Header, error) {
	if !validURL(raw) {
		return nil, nil, errors.New("unexpected subscription URL")
	}
	transport := http.DefaultTransport.(*http.Transport).Clone()
	defer transport.CloseIdleConnections()
	if route.direct {
		transport.Proxy = nil
		transport.ResponseHeaderTimeout = 8 * time.Second
	} else if route.proxy != "" {
		u, err := url.Parse(route.proxy)
		if err != nil || u.Hostname() == "" || !(u.Scheme == "http" || u.Scheme == "https" || u.Scheme == "socks5" || u.Scheme == "socks5h") {
			return nil, nil, errors.New("invalid local proxy")
		}
		transport.Proxy = http.ProxyURL(u)
	}
	client := http.Client{Transport: transport, Timeout: timeout, CheckRedirect: func(req *http.Request, via []*http.Request) error {
		if route.direct && req.URL.Host != via[0].URL.Host {
			return errors.New("unexpected mirror redirect")
		}
		if len(via) > 5 || req.URL.Scheme != "https" || req.URL.User != nil {
			return errors.New("invalid redirect")
		}
		return nil
	}}
	req, err := http.NewRequest("GET", raw, nil)
	if err != nil {
		return nil, nil, errors.New("invalid download URL")
	}
	req.Header.Set("User-Agent", "clash.meta/Domino-"+version)
	response, err := client.Do(req)
	if err != nil {
		return nil, nil, errors.New("subscription request failed")
	}
	defer response.Body.Close()
	if response.StatusCode/100 != 2 {
		return nil, nil, fmt.Errorf("subscription HTTP %d", response.StatusCode)
	}
	b, err := io.ReadAll(io.LimitReader(response.Body, limit+1))
	if err != nil || int64(len(b)) > limit {
		return nil, nil, errors.New("subscription download failed or too large")
	}
	return b, response.Header, nil
}
func independent(profile object, port int, address, secret string) (object, error) {
	mode := strings.ToLower(str(profile["mode"]))
	if mode == "" {
		mode = "rule"
	}
	if mode != "rule" && mode != "global" {
		return nil, errors.New("unsupported profile mode")
	}
	result := object{"mixed-port": port, "external-controller": address, "secret": secret, "bind-address": "127.0.0.1", "allow-lan": false, "mode": mode, "log-level": "warning", "find-process-mode": "off", "profile": object{"store-selected": true}}
	for _, key := range strings.Fields("proxies proxy-groups rules hosts ipv6 unified-delay tcp-concurrent global-client-fingerprint geodata-mode geodata-loader geox-url proxy-providers rule-providers sub-rules") {
		if v, ok := profile[key]; ok {
			result[key] = v
		}
	}
	result["dns"] = object{"enable": true, "listen": "", "enhanced-mode": "redir-host", "use-hosts": true, "use-system-hosts": true, "ipv6": profile["ipv6"] == true, "nameserver": []string{"system"}}
	if len(sequence(result["proxies"]))+len(mapping(result["proxy-providers"])) == 0 {
		return nil, errors.New("no independent proxy nodes")
	}
	if err := validateNodes(sequence(result["proxies"])); err != nil {
		return nil, err
	}
	for _, g := range sequence(result["proxy-groups"]) {
		delete(mapping(g), "interface-name")
		delete(mapping(g), "routing-mark")
	}
	return result, nil
}
func validateNodes(nodes []any) error {
	for _, v := range nodes {
		node := mapping(v)
		if node == nil {
			return errors.New("invalid proxy node")
		}
		server := strings.ToLower(strings.TrimSuffix(strings.Trim(str(node["server"]), "[]"), "."))
		ip := net.ParseIP(server)
		if server == "localhost" || server == "localhost.localdomain" || strings.HasSuffix(server, ".localhost") || ip != nil && (ip.IsLoopback() || ip.IsUnspecified()) {
			return errors.New("profile depends on a local proxy")
		}
		delete(node, "interface-name")
		delete(node, "routing-mark")
	}
	return nil
}

func materialize(profile object, dir, root string, online bool, settings ...options) (int, error) {
	proxy := ""
	roots := resourceRoots(dir, online, settings...)
	if len(settings) > 0 {
		proxy = settings[0]["local-proxy"]
	}
	if err := packageCerts(map[string]any(profile), roots, root, online); err != nil {
		return 0, err
	}
	total := len(sequence(profile["proxies"]))
	for _, kind := range []string{"proxy-providers", "rule-providers"} {
		for name, raw := range mapping(profile[kind]) {
			provider := mapping(raw)
			if provider == nil {
				return 0, errors.New("invalid provider")
			}
			if provider["type"] == "inline" {
				if kind == "proxy-providers" {
					nodes := sequence(provider["payload"])
					if err := validateNodes(nodes); err != nil {
						return 0, err
					}
					total += len(nodes)
				}
				continue
			}
			var data []byte
			certRoots := roots
			var err error
			if !online && str(provider["path"]) != "" {
				path, e := resourcePath(roots, str(provider["path"]))
				if e != nil && !os.IsNotExist(e) {
					return 0, e
				}
				if e == nil {
					certRoots = append([]string{filepath.Dir(path)}, roots...)
					data, err = os.ReadFile(path)
				}
			}
			if len(data) == 0 && provider["type"] == "http" {
				data, _, err = downloadVia(str(provider["url"]), proxy, 45*time.Second)
			}
			if err != nil || len(data) == 0 {
				return 0, errors.New("missing profile provider data")
			}
			if kind == "proxy-providers" {
				payload, e := document(data)
				if e != nil {
					return 0, e
				}
				if e = packageCerts(map[string]any(payload), certRoots, root, online); e != nil {
					return 0, e
				}
				nodes := sequence(payload["proxies"])
				if err = validateNodes(nodes); err != nil {
					return 0, err
				}
				total += len(nodes)
				data, err = canonical(payload)
				if err != nil {
					return 0, err
				}
			}
			resource := filepath.Join("providers", digest([]byte(kind + name))[:24])
			if err = save(filepath.Join(root, resource), data); err != nil {
				return 0, err
			}
			provider["type"], provider["path"] = "file", resource
			delete(provider, "url")
			delete(provider, "interval")
			delete(provider, "header")
		}
	}
	return total, nil
}

func writeSource(root string, profile object, raw []byte, origin, kind string) error {
	files := map[string]string{}
	dest := filepath.Join(root, "source")
	if err := saveJSON(filepath.Join(dest, "config.json"), profile); err != nil {
		return err
	}
	for _, key := range []string{"proxy-providers", "rule-providers"} {
		for _, v := range mapping(profile[key]) {
			rel := str(mapping(v)["path"])
			if rel == "" {
				continue
			}
			path, err := localFile(root, rel)
			if err != nil {
				return err
			}
			data, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			if err = save(filepath.Join(dest, rel), data); err != nil {
				return err
			}
			files[rel] = digest(data)
		}
	}
	for _, name := range geoNames {
		path, e := localFile(root, name)
		if os.IsNotExist(e) {
			continue
		}
		if e != nil {
			return e
		}
		if e = copyFile(path, filepath.Join(dest, name), 0600); e != nil {
			return e
		}
		hash, e := fileHash(path)
		if e != nil {
			return e
		}
		files[name] = hash
	}
	certs, _ := os.ReadDir(filepath.Join(root, "certs"))
	for _, cert := range certs {
		rel := filepath.Join("certs", cert.Name())
		path, e := localFile(root, rel)
		if e != nil {
			return e
		}
		body, e := os.ReadFile(path)
		if e != nil {
			return e
		}
		if e = save(filepath.Join(dest, rel), body); e != nil {
			return e
		}
		files[rel] = digest(body)
	}
	b, err := os.ReadFile(filepath.Join(dest, "config.json"))
	if err != nil {
		return err
	}
	files["config.json"] = digest(b)
	manifest, err := canonical(files)
	if err != nil {
		return err
	}
	label := filepath.Base(origin)
	if u, e := url.Parse(origin); e == nil && u.Hostname() != "" {
		label = u.Hostname()
	}
	parsed, e := document(raw)
	if e != nil {
		return e
	}
	canonicalRaw, e := canonical(parsed)
	if e != nil {
		return e
	}
	if !validName(label) || strings.Contains(label, "://") {
		label = "Profile"
	}
	meta := object{"version": 1, "capture_kind": kind, "origin_label": label, "captured_at": time.Now().UTC().Format(time.RFC3339), "parsed_digest": digest(canonicalRaw), "snapshot_digest": digest(manifest), "files": files}
	identity := object{"kind": kind, "digest": meta["parsed_digest"]}
	if kind == "file" {
		abs, e := filepath.Abs(origin)
		if e != nil {
			return e
		}
		meta["original_path"] = abs
		identity = object{"kind": kind, "path": abs}
		if v2rayFile(abs) {
			meta["origin_label"] = "v2rayN"
			meta["profile_name"] = "v2rayN"
		} else if info, e := vergeProfile(abs); e == nil {
			meta["profile_name"] = info.name
			meta["profile_id"] = info.id
			meta["association"] = "index"
			meta["capture_kind"] = info.kind
			if info.kind == "verge-profile" {
				meta["association"] = "selected-profile"
			}
			identity = object{"kind": info.kind, "profile_id": info.id, "client_root": info.root}
		}
	}
	id, e := canonical(identity)
	if e != nil {
		return e
	}
	meta["identity"] = digest(id)
	if e = saveJSON(filepath.Join(dest, "metadata.json"), meta); e != nil {
		return e
	}
	_, e = verifySource(dest)
	return e
}

func resourcePath(roots []string, name string) (string, error) {
	for _, root := range roots {
		if filepath.IsAbs(name) {
			base, _ := filepath.Abs(root)
			if !strings.HasPrefix(filepath.Clean(name), base+"/") {
				continue
			}
		}
		p, e := localFile(root, name)
		if e == nil {
			return p, nil
		}
		if !os.IsNotExist(e) {
			return "", e
		}
	}
	return "", os.ErrNotExist
}
func packageCerts(value any, roots []string, dest string, online bool) error {
	switch v := value.(type) {
	case []any:
		for _, item := range v {
			if err := packageCerts(item, roots, dest, online); err != nil {
				return err
			}
		}
	case map[string]any:
		for k, item := range v {
			if k == "certificate" || k == "private-key" {
				name := str(item)
				if name == "" || strings.Contains(name, "-----BEGIN") || k == "private-key" && strings.EqualFold(str(v["type"]), "wireguard") {
					continue
				}
				if online {
					return errors.New("subscription cannot reference local certificate files")
				}
				path, err := resourcePath(roots, name)
				if err != nil {
					return err
				}
				b, err := os.ReadFile(path)
				if err != nil {
					return err
				}
				rel := filepath.Join("certs", digest(b)[:24]+".pem")
				if err = save(filepath.Join(dest, rel), b); err != nil {
					return err
				}
				v[k] = rel
			} else if err := packageCerts(item, roots, dest, online); err != nil {
				return err
			}
		}
	}
	return nil
}
