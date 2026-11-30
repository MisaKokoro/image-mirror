package main

import (
	"flag"
	"log"
	"net/http"
	"strings"
	"time"
)

func main() {
	listen := flag.String("listen", "127.0.0.1:5000", "HTTP listen address")
	master := flag.String("master", "", "Mooncake master host:port")
	metadata := flag.String("metadata", "", "Mooncake metadata endpoint")
	local := flag.String("local", "", "Mooncake client network address")
	prefix := flag.String("prefix", "image-mirror/v1", "Mooncake key prefix")
	ns := flag.String("default-registry", "docker.io", "registry for requests without ns")
	timeout := flag.Duration("timeout", 10*time.Second, "timeout per storage read or upstream range")
	flag.Parse()
	if *master == "" || *local == "" || *metadata == "" || *timeout <= 0 || strings.Trim(*prefix, "/") == "" {
		flag.Usage()
		log.Fatal("invalid Mooncake configuration")
	}
	s, err := openStore(*local, *metadata, *master)
	if err != nil {
		log.Fatal(err)
	}
	defer s.Close()
	handler := mirror{s, strings.Trim(*prefix, "/") + "/", *ns, *timeout}
	server := http.Server{Addr: *listen, Handler: handler, ReadHeaderTimeout: 10 * time.Second, IdleTimeout: 90 * time.Second}
	log.Printf("serving image mirror on %s", *listen)
	log.Fatal(server.ListenAndServe())
}
