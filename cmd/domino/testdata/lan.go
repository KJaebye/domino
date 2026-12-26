// SPDX-License-Identifier: GPL-3.0-only
// Run separately so a new test binary does not also change the LAN server's identity.
package main

import (
	"crypto/rand"
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
	"time"
)

func main() {
	if len(os.Args) != 2 || !net.ParseIP(os.Args[1]).IsPrivate() {
		log.Fatal("expected a local private IPv4 address")
	}
	ip := os.Args[1]
	l, e := net.Listen("tcp4", net.JoinHostPort(ip, "0"))
	if e != nil {
		log.Fatal(e)
	}
	var id [16]byte
	if _, e = rand.Read(id[:]); e != nil {
		log.Fatal(e)
	}
	path := fmt.Sprintf("/%x", id)
	server := http.Server{ReadHeaderTimeout: time.Second, Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		host, _, _ := net.SplitHostPort(r.RemoteAddr)
		if host != ip || r.URL.Path != path {
			w.WriteHeader(404)
			return
		}
		w.WriteHeader(204)
	})}
	time.AfterFunc(15*time.Minute, func() { server.Close() })
	fmt.Println("http://" + l.Addr().String() + path)
	if e := server.Serve(l); e != http.ErrServerClosed {
		log.Fatal(e)
	}
}
