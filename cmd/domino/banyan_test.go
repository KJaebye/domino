// SPDX-License-Identifier: GPL-3.0-only
package main

import (
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

func TestBanyanGeo(t *testing.T) {
	t.Setenv("DOMINO_RESOURCE_BASE", "")
	a := newApp(t.TempDir())
	for _, file := range []string{"Country.mmdb", "geosite.dat", "geoip.dat"} {
		if e := save(filepath.Join(a.data, file), []byte("isolated fixture")); e != nil {
			t.Fatal(e)
		}
	}
	rules := []any{"DOMAIN-SUFFIX,cn,DIRECT", "GEOSITE,CN,DIRECT", "GEOIP,CN,DIRECT", "MATCH,Banyan"}
	for _, custom := range []bool{true, false} {
		p := object{"rules": append([]any{}, rules...), "geodata-mode": custom}
		const base = "https://downloads.oetree.cc/geo/"
		expected := map[string]any{"geosite": base + "geosite.dat", "mmdb": base + "Country.mmdb", "geoip": base + "geoip.dat"}
		if custom {
			p["geox-url"] = object{"geosite": "https://example.invalid/site", "asn": "keep"}
			expected["geosite"] = "https://example.invalid/site"
			expected["asn"] = "keep"
		}
		root := t.TempDir()
		if e := a.copyGeo(p, root, t.TempDir(), true); e != nil {
			t.Fatal(e)
		}
		if !reflect.DeepEqual(mapping(p["geox-url"]), expected) || !reflect.DeepEqual(p["rules"], rules) {
			t.Fatal("incorrect Geo defaults or rule order")
		}
		for _, file := range []string{"Country.mmdb", "geosite.dat", "geoip.dat"} {
			_, e := os.Stat(filepath.Join(root, file))
			if (e == nil) != (file == "geosite.dat" || custom && file == "geoip.dat" || !custom && file == "Country.mmdb") {
				t.Fatal(file, e)
			}
		}
	}
	direct := object{"rules": []any{"MATCH,Banyan"}}
	if e := a.copyGeo(direct, t.TempDir(), t.TempDir(), true); e != nil || direct["geox-url"] != nil {
		t.Fatal("all-proxy profile was changed")
	}
}
