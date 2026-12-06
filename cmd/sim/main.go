// Command sim: lab simulator/controller. Runs ON YOUR MACHINE (needs docker)
// and serves a panel with step-by-step scenarios (narrated, automatic or one
// step at a time) and standalone actions that really execute: split/merge
// islands, add/stop nodes, generate transactions, pause and boost miners,
// double spend...
//
// The panel is in English by default, with Brazilian Portuguese available
// (scenario and action texts carry both languages; see scenarios.go).
//
//	go run ./cmd/sim            # panel at http://localhost:18070
//	go run ./cmd/sim -list      # lists the scenarios
//	go run ./cmd/sim -run split-and-reorg -auto   # runs a scenario in the terminal
package main

import (
	"bufio"
	"embed"
	"encoding/json"
	"flag"
	"fmt"
	"io/fs"
	"log"
	"net/http"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"time"
)

//go:embed ui
var uiFS embed.FS

const outDir = "/tmp/minibtc-sim" // txgen logs (mounted into the containers)

// Step is one scenario step. Title/Narration are English; the *PT fields
// carry the pt-BR text used by the panel when Portuguese is selected.
type Step struct {
	Title       string   `json:"title"`
	TitlePT     string   `json:"titlePt"`
	Narration   string   `json:"narration"`
	NarrationPT string   `json:"narrationPt"`
	Action      string   `json:"action"`
	Args        []string `json:"args"`
}

// Scenario is a narrated script of steps (English + pt-BR texts).
type Scenario struct {
	ID            string `json:"id"`
	Title         string `json:"title"`
	TitlePT       string `json:"titlePt"`
	Description   string `json:"description"`
	DescriptionPT string `json:"descriptionPt"`
	Steps         []Step `json:"steps"`
}

type sim struct {
	dir string

	mu       sync.Mutex
	busy     bool
	scenario *Scenario
	index    int  // next step to execute
	auto     bool // automatic mode
	stopAuto bool
	lastDS   [2]string // txids of the last double spend
	subs     map[chan string]struct{}
	history  []string
}

func main() {
	listen := flag.String("listen", "127.0.0.1:18070", "panel address")
	dir := flag.String("dir", ".", "repository root (where docker-compose.yml lives)")
	list := flag.Bool("list", false, "list the scenarios and exit")
	run := flag.String("run", "", "run a scenario in the terminal (no panel)")
	auto := flag.Bool("auto", false, "with -run: do not wait for ENTER between steps")
	flag.Parse()
	os.MkdirAll(outDir, 0o777)
	os.Chmod(outDir, 0o777)

	s := &sim{dir: *dir, subs: map[chan string]struct{}{}}
	if *list {
		for _, sc := range scenarios {
			fmt.Printf("%-18s %s\n", sc.ID, sc.Title)
		}
		return
	}
	if *run != "" {
		s.runTerminal(*run, *auto)
		return
	}

	mux := http.NewServeMux()
	ui, _ := fs.Sub(uiFS, "ui")
	mux.Handle("GET /", http.FileServerFS(ui))
	mux.HandleFunc("GET /api/scenarios", func(w http.ResponseWriter, r *http.Request) { writeJSON(w, scenarios) })
	mux.HandleFunc("GET /api/actions", func(w http.ResponseWriter, r *http.Request) { writeJSON(w, actionCatalog) })
	mux.HandleFunc("GET /api/state", func(w http.ResponseWriter, r *http.Request) { writeJSON(w, s.state()) })
	mux.HandleFunc("POST /api/load", func(w http.ResponseWriter, r *http.Request) {
		id := r.URL.Query().Get("id")
		s.mu.Lock()
		defer s.mu.Unlock()
		for i := range scenarios {
			if scenarios[i].ID == id {
				s.scenario, s.index, s.auto = &scenarios[i], 0, false
				writeJSON(w, map[string]string{"ok": id})
				return
			}
		}
		http.Error(w, "unknown scenario", 404)
	})
	mux.HandleFunc("POST /api/next", func(w http.ResponseWriter, r *http.Request) { go s.next(); writeJSON(w, "ok") })
	mux.HandleFunc("POST /api/auto", func(w http.ResponseWriter, r *http.Request) {
		on := r.URL.Query().Get("on") == "1"
		s.mu.Lock()
		s.auto, s.stopAuto = on, !on
		s.mu.Unlock()
		if on {
			go s.autoLoop()
		}
		writeJSON(w, "ok")
	})
	mux.HandleFunc("POST /api/action", func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Action string
			Args   []string
		}
		json.NewDecoder(r.Body).Decode(&req)
		go s.exec(Step{Title: "manual action: " + req.Action, Action: req.Action, Args: req.Args})
		writeJSON(w, "ok")
	})
	mux.HandleFunc("GET /api/log", s.stream)
	log.Printf("simulator at http://%s (topology: http://localhost:18080)", *listen)
	log.Fatal(http.ListenAndServe(*listen, mux))
}

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(v)
}

func (s *sim) state() map[string]any {
	s.mu.Lock()
	defer s.mu.Unlock()
	st := map[string]any{"busy": s.busy, "auto": s.auto, "index": s.index}
	if s.scenario != nil {
		st["scenario"] = s.scenario.ID
	}
	return st
}

// ---------- live log (SSE) ----------

func (s *sim) logf(format string, args ...any) {
	line := fmt.Sprintf(format, args...)
	fmt.Println(line)
	s.mu.Lock()
	s.history = append(s.history, line)
	if len(s.history) > 500 {
		s.history = s.history[len(s.history)-500:]
	}
	for ch := range s.subs {
		select {
		case ch <- line:
		default:
		}
	}
	s.mu.Unlock()
}

func (s *sim) stream(w http.ResponseWriter, r *http.Request) {
	fl, _ := w.(http.Flusher)
	w.Header().Set("Content-Type", "text/event-stream")
	ch := make(chan string, 256)
	s.mu.Lock()
	hist := append([]string{}, s.history...)
	s.subs[ch] = struct{}{}
	s.mu.Unlock()
	defer func() { s.mu.Lock(); delete(s.subs, ch); s.mu.Unlock() }()
	for _, l := range hist {
		fmt.Fprintf(w, "data: %s\n\n", jsonLine(l))
	}
	fl.Flush()
	for {
		select {
		case <-r.Context().Done():
			return
		case l := <-ch:
			fmt.Fprintf(w, "data: %s\n\n", jsonLine(l))
			fl.Flush()
		}
	}
}

func jsonLine(l string) string { b, _ := json.Marshal(l); return string(b) }

// ---------- execution ----------

func (s *sim) next() {
	s.mu.Lock()
	if s.scenario == nil || s.busy || s.index >= len(s.scenario.Steps) {
		s.mu.Unlock()
		return
	}
	step := s.scenario.Steps[s.index]
	s.index++
	s.mu.Unlock()
	s.exec(step)
}

func (s *sim) autoLoop() {
	for {
		s.mu.Lock()
		done := s.stopAuto || s.scenario == nil || s.index >= len(s.scenario.Steps)
		if done {
			s.auto = false
		}
		s.mu.Unlock()
		if done {
			return
		}
		s.next()
		time.Sleep(time.Second)
	}
}

func (s *sim) exec(st Step) {
	s.mu.Lock()
	if s.busy {
		s.mu.Unlock()
		s.logf("⚠ a step is already running; please wait")
		return
	}
	s.busy = true
	s.mu.Unlock()
	defer func() { s.mu.Lock(); s.busy = false; s.mu.Unlock() }()

	s.logf("§ %s", st.Title)
	if st.Narration != "" {
		s.logf("» %s", st.Narration)
	}
	if err := s.do(st.Action, st.Args); err != nil {
		s.logf("✘ error: %v", err)
		return
	}
	s.logf("✔ done")
}

// sh runs a command in the repository directory and streams its output.
func (s *sim) sh(cmd string) error {
	s.logf("$ %s", cmd)
	c := exec.Command("bash", "-c", cmd)
	c.Dir = s.dir
	out, _ := c.StdoutPipe()
	c.Stderr = c.Stdout
	if err := c.Start(); err != nil {
		return err
	}
	sc := bufio.NewScanner(out)
	for sc.Scan() {
		line := sc.Text()
		if strings.Contains(line, "Container ") && (strings.Contains(line, "Creat") || strings.Contains(line, "Start") || strings.Contains(line, "Running")) {
			continue // docker compose noise
		}
		s.logf("  %s", line)
	}
	return c.Wait()
}

func (s *sim) shOut(cmd string) (string, error) {
	c := exec.Command("bash", "-c", cmd)
	c.Dir = s.dir
	b, err := c.CombinedOutput()
	return strings.TrimSpace(string(b)), err
}

func arg(a []string, i int, def string) string {
	if i < len(a) && a[i] != "" {
		return a[i]
	}
	return def
}

var islands = []string{"a", "b", "c"}

func (s *sim) do(action string, a []string) error {
	switch action {
	case "reset-lab":
		return s.sh("docker compose --profile late --profile tools down -v --remove-orphans >/dev/null 2>&1; docker rm -f $(docker ps -aq --filter name=minibtc-txgen) $(docker ps -aq --filter name=minibtc-miner-boost) >/dev/null 2>&1; docker compose up -d --build 2>&1 | tail -2 && until curl -sf localhost:18080/api/snapshot >/dev/null; do sleep 1; done && echo lab is up")
	case "status":
		return s.sh("./scripts/status.sh")
	case "wait":
		secs, _ := strconv.Atoi(arg(a, 0, "30"))
		for left := secs; left > 0; left -= 15 {
			time.Sleep(time.Duration(min(left, 15)) * time.Second)
			if out, err := s.shOut("./scripts/status.sh | head -1"); err == nil {
				s.logf("  … %ds: %s", secs-left+min(left, 15), out)
			}
		}
		return nil
	case "split":
		return s.sh(fmt.Sprintf("./scripts/split.sh %s %s; ./scripts/split.sh %s %s", arg(a, 0, "a"), arg(a, 1, "b"), arg(a, 1, "b"), arg(a, 0, "a")))
	case "isolate-all":
		var cmds []string
		for _, x := range islands {
			for _, y := range islands {
				if x != y {
					cmds = append(cmds, fmt.Sprintf("./scripts/split.sh %s %s", x, y))
				}
			}
		}
		return s.sh(strings.Join(cmds, "; ") + "; echo islands isolated")
	case "merge":
		return s.sh(fmt.Sprintf("./scripts/merge.sh %s %s %s", arg(a, 0, "a"), arg(a, 1, "b"), arg(a, 2, "2")))
	case "merge-all":
		return s.sh("./scripts/merge.sh a b " + arg(a, 0, "2") + " && ./scripts/merge.sh c a " + arg(a, 0, "2"))
	case "wait-partition":
		return s.sh(`until [ "$(curl -s localhost:18080/api/snapshot | python3 -c 'import json,sys;print(json.load(sys.stdin)["components"])')" -ge 2 ]; do sleep 3; done; echo "partition confirmed"; ./scripts/status.sh | head -1`)
	case "add-node", "remove-node":
		isl := arg(a, 0, "a")
		n, _ := s.shOut("docker compose ps -q " + isl + " | wc -l")
		cur, _ := strconv.Atoi(n)
		if action == "add-node" {
			cur++
		} else {
			cur = max(cur-1, 1)
		}
		return s.sh(fmt.Sprintf("docker compose up -d --no-deps --no-recreate --scale %s=%d %s 2>&1 | grep -v Running; echo island %s now has %d nodes", isl, cur, isl, isl, cur))
	case "stop-node":
		return s.sh("docker stop minibtc-" + arg(a, 0, "a-1") + " >/dev/null && echo 'node " + arg(a, 0, "a-1") + " stopped (data preserved)'")
	case "start-node":
		return s.sh("docker start minibtc-" + arg(a, 0, "a-1") + " >/dev/null && echo node " + arg(a, 0, "a-1") + " restarted")
	case "stop-bridge":
		from, to := arg(a, 0, "a"), arg(a, 1, "b")
		return s.sh(fmt.Sprintf(`for c in $(docker compose ps -q %s); do if docker inspect -f '{{range $n, $_ := .NetworkSettings.Networks}}{{$n}} {{end}}' $c | grep -q minibtc_net_%s; then n=$(docker inspect -f '{{.Name}}' $c | sed 's#^/minibtc-##'); docker stop $c >/dev/null; echo "bridge $n taken down"; break; fi; done`, from, to))
	case "restart-stopped":
		return s.sh(`ids=$(docker ps -aq --filter label=com.docker.compose.project=minibtc --filter status=exited); [ -n "$ids" ] && docker start $ids >/dev/null; echo restarted`)
	case "bridges":
		return s.sh("./scripts/bridges.sh")
	case "transactions":
		isl, rate, secs := arg(a, 0, "a"), arg(a, 1, "5"), arg(a, 2, "60")
		high := arg(a, 3, "0")
		// each island's miner wallets: they always have coins on the current chain
		from := map[string]string{"a": "alice,carol", "b": "bob,dave", "c": "erin,frank"}[isl]
		extra := ""
		if high != "0" {
			extra = fmt.Sprintf("-fee-high 0.005 -high-pct %s", high)
		}
		name := "minibtc-txgen-sim-" + isl
		return s.sh(fmt.Sprintf(`docker rm -f %s >/dev/null 2>&1; docker compose run -d --rm --no-deps --name %s -v %s:/out --entrypoint txgen wallet -node http://%s:8080 -from %s -to %s -outputs 2 -rate %s -duration %ss -log /out/%s.jsonl %s >/dev/null && echo "generating ~%s tx/s on island %s for %ss (log: %s/%s.jsonl)"`,
			name, name, outDir, isl, from, from, rate, secs, isl, extra, rate, isl, secs, outDir, isl))
	case "stop-transactions":
		return s.sh(`ids=$(docker ps -aq --filter name=minibtc-txgen); [ -n "$ids" ] && docker rm -f $ids >/dev/null; echo generators stopped`)
	case "pause-miner":
		return s.sh("docker compose pause miner-" + arg(a, 0, "a") + " >/dev/null && echo miner of island " + arg(a, 0, "a") + " paused")
	case "resume-miner":
		return s.sh("docker compose unpause miner-" + arg(a, 0, "a") + " >/dev/null 2>&1; echo miner of island " + arg(a, 0, "a") + " active")
	case "boost":
		isl, th := arg(a, 0, "c"), arg(a, 1, "4")
		pay := map[string]string{"a": "alice,carol", "b": "bob,dave", "c": "erin,frank"}[isl]
		name := "minibtc-miner-boost-" + isl
		return s.sh(fmt.Sprintf(`docker rm -f %s >/dev/null 2>&1; docker compose run -d --rm --no-deps --name %s miner-%s -node http://%s:8080 -payout %s -threads %s -tag reforco -max-txs 50 >/dev/null && echo "island %s boosted with +%s threads"`, name, name, isl, isl, pay, th, isl, th))
	case "unboost":
		return s.sh(`ids=$(docker ps -aq --filter name=minibtc-miner-boost); [ -n "$ids" ] && docker rm -f $ids >/dev/null; echo boosts removed`)
	case "wait-leader":
		isl := arg(a, 0, "c")
		return s.sh(fmt.Sprintf(`until curl -s localhost:18080/api/snapshot | python3 -c 'import json,sys;s=json.load(sys.stdin);sys.exit(0 if all(n.startswith("%s-") for n in s["chains"][0]["nodes"]) else 1)'; do sleep 5; done; echo "island %s now has the chain with the MOST WORK"; ./scripts/scenario.sh work`, isl, isl))
	case "work":
		return s.sh("./scripts/scenario.sh work")
	case "late-node":
		return s.sh("docker compose --profile late up -d --no-deps late 2>&1 | tail -1; python3 scripts/snap.py wait-synced late 180")
	case "double-spend":
		return s.doubleSpend(arg(a, 0, "a"), arg(a, 1, "c"), arg(a, 2, "dave"), arg(a, 3, "20"))
	case "check-double-spend":
		s.mu.Lock()
		ds := s.lastDS
		s.mu.Unlock()
		if ds[0] == "" {
			return fmt.Errorf("no double spend recorded")
		}
		return s.sh(fmt.Sprintf(`for t in %s %s; do curl -s localhost:18080/node/a-1/api/tx/$t | python3 -c "import json,sys;d=json.load(sys.stdin);print('  tx $t'[:16]+'…', '→', d.get('status') or 'NO LONGER EXISTS (lost the double spend)', d.get('location',{}).get('confirmations',''))"; done`, ds[0], ds[1]))
	case "fee-analysis":
		return s.sh("python3 scripts/feemarket.py " + outDir + "/" + arg(a, 0, "a") + ".jsonl http://localhost:18080/node/a-1")
	}
	return fmt.Errorf("unknown action: %s", action)
}

// doubleSpend uses the CLI (a "naive" wallet with NO memory of its spends, as
// a malicious payer would do) to spend the same coin on two islands. It parses
// the wallet output: success lines start with "tx <txid>"; error lines are
// kept for the log (the "error:" prefix).
func (s *sim) doubleSpend(x, y, from, amount string) error {
	alice := "alice"
	bob := "bob"
	var ids [2]string
	for i, isl := range []string{x, y} {
		to := alice
		if i == 1 {
			to = bob
		}
		out, err := s.shOut(fmt.Sprintf("docker compose run --rm --no-deps wallet send -node http://%s:8080 -from %s -to %s -amount %s -fee 0.001 2>&1 | grep -E 'tx |error'", isl, from, to, amount))
		s.logf("  island %s: %s → %s: %s", isl, from, to, out)
		if err != nil || !strings.HasPrefix(out, "tx ") {
			return fmt.Errorf("send on island %s failed", isl)
		}
		ids[i] = strings.Fields(out)[1]
	}
	in := func(isl, id string) string {
		o, _ := s.shOut(fmt.Sprintf(`curl -s localhost:18080/node/%s-1/api/tx/%s | python3 -c "import json,sys;d=json.load(sys.stdin);print(','.join(i['prev']['txid'][:12]+':'+str(i['prev']['index']) for i in d['tx']['inputs']))"`, isl, id))
		return o
	}
	ia, ib := in(x, ids[0]), in(y, ids[1])
	s.logf("  inputs: island %s spends %s | island %s spends %s", x, ia, y, ib)
	if ia == ib {
		s.logf("  ⚠ DOUBLE SPEND: both transactions spend the SAME coin; each island thinks its own is the valid one")
	} else {
		s.logf("  (the wallets picked different coins: no conflict this time)")
	}
	s.mu.Lock()
	s.lastDS = ids
	s.mu.Unlock()
	return nil
}

func (s *sim) runTerminal(id string, auto bool) {
	for i := range scenarios {
		if scenarios[i].ID != id {
			continue
		}
		sc := scenarios[i]
		fmt.Printf("\n%s\n%s\n", sc.Title, sc.Description)
		in := bufio.NewReader(os.Stdin)
		for j, st := range sc.Steps {
			if !auto {
				fmt.Printf("\n[%d/%d] %s — ENTER to execute ", j+1, len(sc.Steps), st.Title)
				in.ReadString('\n')
			}
			s.exec(st)
		}
		return
	}
	log.Fatalf("unknown scenario: %s (use -list)", id)
}
