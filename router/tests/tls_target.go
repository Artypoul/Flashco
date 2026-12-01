package main

import (
	"crypto/tls"
	"flag"
	"log"
	"net/http"
	"time"
)

func main() {
	listen := flag.String("listen", "127.0.0.1:8443", "loopback listener")
	cert := flag.String("cert", "", "temporary test certificate")
	key := flag.String("key", "", "temporary test key")
	flag.Parse()
	server := &http.Server{
		Addr: *listen,
		TLSConfig: &tls.Config{
			MinVersion:       tls.VersionTLS13,
			MaxVersion:       tls.VersionTLS13,
			CurvePreferences: []tls.CurveID{tls.X25519MLKEM768, tls.X25519},
		},
		Handler: http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			_, _ = w.Write([]byte("Flashco local TLS test target"))
		}),
		ReadHeaderTimeout: 15 * time.Second,
		IdleTimeout:       30 * time.Second,
	}
	log.Fatal(server.ListenAndServeTLS(*cert, *key))
}
