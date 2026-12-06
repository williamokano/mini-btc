// Comando beacon: canal secundário, leve e de "conhecimento comum".
//
// Cada nó publica aqui, a cada poucos segundos, um resumo de ~1,5 KB da sua
// cadeia (altura, trabalho, cabeçalho da ponta e o block locator) e lê os
// resumos dos outros. Se alguém anuncia uma cadeia mais pesada que o nó não
// recebe pelo P2P, o nó sabe que está numa partição menor.
//
// No mundo real isso seria um canal independente das rotas TCP do P2P:
// cabeçalhos por satélite (Blockstream Satellite), DNS, rádio, um site HTTPS
// espelhado... O conteúdo NÃO é confiável: o nó verifica o proof-of-work do
// cabeçalho anunciado (mentir exige minerar de verdade) e só usa isso para
// AVISAR, nunca para escolher cadeia.
package main

import (
	"flag"
	"log"
	"net/http"
	"time"

	"minibtc/internal/node"
)

func main() {
	listen := flag.String("listen", ":8080", "endereço HTTP")
	ttl := flag.Duration("ttl", time.Minute, "por quanto tempo um anúncio vale")
	flag.Parse()
	log.SetFlags(log.Ltime)
	log.SetPrefix("[beacon] ")
	log.Printf("beacon em %s", *listen)
	log.Fatal(http.ListenAndServe(*listen, node.BeaconHandler(*ttl)))
}
