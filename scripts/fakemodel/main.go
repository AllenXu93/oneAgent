// Command fakemodel serves internal/fakemodel on a local port, for running a real agent
// CLI against it. It prints the base URL on the first line of stdout.
//
//	go run ./scripts/fakemodel [-addr 127.0.0.1:0]
package main

import (
	"flag"
	"fmt"
	"log"
	"net"
	"net/http"

	"github.com/AllenXu93/oneAgent/internal/fakemodel"
)

func main() {
	addr := flag.String("addr", "127.0.0.1:0", "listen address")
	flag.Parse()
	listener, err := net.Listen("tcp", *addr)
	if err != nil {
		log.Fatal(err)
	}
	fmt.Printf("http://%s/v1\n", listener.Addr())
	log.Fatal(http.Serve(listener, (&fakemodel.Server{}).Handler()))
}
