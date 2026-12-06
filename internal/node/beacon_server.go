package node

import (
	"encoding/json"
	"net/http"
	"sync"
	"time"
)

// BeaconHandler is the secondary-channel server (used by cmd/beacon and tests).
func BeaconHandler(ttl time.Duration) http.Handler {
	var mu sync.Mutex
	latest := map[string]BeaconSummary{}
	mux := http.NewServeMux()
	mux.HandleFunc("POST /announce", func(w http.ResponseWriter, r *http.Request) {
		var s BeaconSummary
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 16<<10)).Decode(&s); err != nil || s.NodeID == "" {
			http.Error(w, "invalid announcement", 400)
			return
		}
		s.Received = time.Now().Unix()
		mu.Lock()
		latest[s.NodeID] = s
		mu.Unlock()
		w.WriteHeader(204)
	})
	mux.HandleFunc("GET /summaries", func(w http.ResponseWriter, r *http.Request) {
		network := r.URL.Query().Get("network")
		cutoff := time.Now().Add(-ttl).Unix()
		out := []BeaconSummary{}
		mu.Lock()
		for id, s := range latest {
			if s.Received < cutoff {
				delete(latest, id)
				continue
			}
			if network == "" || s.Network == network {
				out = append(out, s)
			}
		}
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(out)
	})
	return mux
}
