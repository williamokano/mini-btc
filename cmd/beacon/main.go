// Command beacon: a lightweight, "common knowledge" secondary channel.
//
// Every few seconds, each node publishes here a ~1.5 KB summary of its chain
// (height, work, tip header and the block locator) and reads the others'
// summaries. If someone announces a heavier chain that the node is not
// receiving over P2P, the node knows it is in a smaller partition.
//
// In the real world this would be a channel independent of the P2P TCP routes:
// headers via satellite (Blockstream Satellite), DNS, radio, a mirrored HTTPS
// site... The content is NOT trusted: the node verifies the proof-of-work of the
// announced header (lying requires actually mining) and only uses it to
// WARN, never to choose a chain.
package main

import (
	"flag"
	"log"
	"net/http"
	"time"

	"minibtc/internal/node"
)

func main() {
	listen := flag.String("listen", ":8080", "HTTP address")
	ttl := flag.Duration("ttl", time.Minute, "how long an announcement stays valid")
	flag.Parse()
	log.SetFlags(log.Ltime)
	log.SetPrefix("[beacon] ")
	log.Printf("beacon on %s", *listen)
	log.Fatal(http.ListenAndServe(*listen, node.BeaconHandler(*ttl)))
}
