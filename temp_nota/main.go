package main

import (
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"os"
	"sync"
	"time"
)

// -----------------------------------------------------------------------------
// State
// -----------------------------------------------------------------------------

type note struct {
	Text      string    `json:"text"`
	Version   int       `json:"version"`
	UpdatedAt time.Time `json:"updated_at"`
}

var (
	mu       sync.Mutex
	current  note
	dataFile string
	ttl      time.Duration
)

func loadFromDisk() {
	b, err := os.ReadFile(dataFile)
	if err != nil {
		return
	}
	json.Unmarshal(b, &current) //nolint:errcheck
}

func saveToDisk() {
	b, _ := json.Marshal(current)
	os.WriteFile(dataFile, b, 0600) //nolint:errcheck
}

func isExpired() bool {
	return !current.UpdatedAt.IsZero() && time.Since(current.UpdatedAt) > ttl
}

// -----------------------------------------------------------------------------
// Handlers
// -----------------------------------------------------------------------------

func editorHandler(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Robots-Tag", "noindex, nofollow")
	fmt.Fprint(w, page)
}

func textHandler(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Type", "application/json")

	switch r.Method {
	case http.MethodGet:
		mu.Lock()
		defer mu.Unlock()
		if isExpired() {
			current = note{}
			saveToDisk()
		}
		var expiresIn int64
		if !current.UpdatedAt.IsZero() {
			if rem := ttl - time.Since(current.UpdatedAt); rem > 0 {
				expiresIn = int64(rem.Seconds())
			}
		}
		json.NewEncoder(w).Encode(map[string]any{ //nolint:errcheck
			"text":       current.Text,
			"version":    current.Version,
			"expires_in": expiresIn,
		})

	case http.MethodPut:
		var req struct {
			Text    string `json:"text"`
			Version int    `json:"version"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, "bad request", http.StatusBadRequest)
			return
		}
		mu.Lock()
		defer mu.Unlock()
		if isExpired() {
			current = note{}
		}
		if req.Version != current.Version {
			w.WriteHeader(http.StatusConflict)
			json.NewEncoder(w).Encode(map[string]any{ //nolint:errcheck
				"text":    current.Text,
				"version": current.Version,
			})
			return
		}
		current.Text = req.Text
		current.Version++
		current.UpdatedAt = time.Now()
		saveToDisk()
		json.NewEncoder(w).Encode(map[string]any{ //nolint:errcheck
			"version":    current.Version,
			"expires_in": int64(ttl.Seconds()),
		})

	default:
		http.NotFound(w, r)
	}
}

func clearHandler(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.NotFound(w, r)
		return
	}
	mu.Lock()
	current = note{}
	saveToDisk()
	mu.Unlock()
	w.WriteHeader(http.StatusNoContent)
}

// -----------------------------------------------------------------------------
// Main
// -----------------------------------------------------------------------------

func main() {
	dataFile = os.Getenv("DATA")
	if dataFile == "" {
		dataFile = "note.json"
	}

	ttlStr := os.Getenv("TTL")
	if ttlStr == "" {
		ttlStr = "60m"
	}
	var err error
	ttl, err = time.ParseDuration(ttlStr)
	if err != nil {
		log.Fatalf("invalid TTL %q: %v", ttlStr, err)
	}

	port := os.Getenv("PORT")
	if port == "" {
		port = "8080"
	}

	loadFromDisk()

	mux := http.NewServeMux()
	mux.HandleFunc("/text", textHandler)
	mux.HandleFunc("/clear", clearHandler)
	mux.HandleFunc("/", editorHandler)

	log.Printf("listening on :%s  ttl: %s", port, ttl)
	log.Fatal(http.ListenAndServe(":"+port, mux))
}

// -----------------------------------------------------------------------------
// Embedded UI — derived from window.location.pathname so no templating needed
// -----------------------------------------------------------------------------

const page = `<!DOCTYPE html>
<html lang="en">
<head>
<meta charset="utf-8">
<meta name="viewport" content="width=device-width, initial-scale=1">
<title>scratch</title>
<style>
*{box-sizing:border-box;margin:0;padding:0}
html,body{height:100%;background:#1c1c1c;color:#ddd;font-family:monospace}
body{display:flex;flex-direction:column}
#pad{
  flex:1;width:100%;
  background:#1c1c1c;color:#ddd;
  font-family:monospace;font-size:15px;line-height:1.6;
  padding:16px;border:none;resize:none;outline:none;
}
#bar{
  display:flex;align-items:center;gap:8px;
  padding:6px 12px;
  background:#111;border-top:1px solid #333;
  font-size:12px;color:#666;
  user-select:none;
}
#status{flex:1}
button{
  background:#242424;color:#bbb;
  border:1px solid #444;padding:3px 10px;
  font-size:12px;font-family:monospace;
  cursor:pointer;border-radius:3px;
}
button:hover{background:#333}
</style>
</head>
<body>
<textarea id="pad" spellcheck="false" autocomplete="off" autofocus></textarea>
<div id="bar">
  <span id="status">loading…</span>
  <button onclick="doCopy()">copy</button>
  <button onclick="doCopyAndClear()">copy &amp; clear</button>
  <button onclick="doClear()">clear</button>
</div>
<script>
const textURL  = '/text';
const clearURL = '/clear';

let version    = 0;
let saveTimer  = null;
let expiresIn  = 0;
let tickTimer  = null;

const pad    = document.getElementById('pad');
const status = document.getElementById('status');

function setStatus(msg) { status.textContent = msg; }

function fmtExpiry(s) {
  if (s <= 0) return 'expired';
  const h = Math.floor(s / 3600);
  const m = Math.floor((s % 3600) / 60);
  return h > 0 ? 'expires in ' + h + 'h ' + m + 'm'
               : 'expires in ' + m + 'm';
}

function startTick() {
  clearInterval(tickTimer);
  tickTimer = setInterval(() => {
    if (expiresIn > 0) expiresIn--;
    if (document.activeElement !== pad && pad.value)
      setStatus(fmtExpiry(expiresIn));
  }, 1000);
}

async function load() {
  try {
    const r = await fetch(textURL);
    const d = await r.json();
    pad.value  = d.text;
    version    = d.version;
    expiresIn  = d.expires_in || 0;
    setStatus(d.text ? fmtExpiry(expiresIn) : 'empty');
    startTick();
  } catch { setStatus('error — could not load'); }
}

pad.addEventListener('input', () => {
  setStatus('saving…');
  clearTimeout(saveTimer);
  saveTimer = setTimeout(doSave, 500);
});

async function doSave() {
  try {
    const r = await fetch(textURL, {
      method: 'PUT',
      headers: {'Content-Type': 'application/json'},
      body: JSON.stringify({text: pad.value, version}),
    });
    if (r.ok) {
      const d = await r.json();
      version   = d.version;
      expiresIn = d.expires_in || 0;
      setStatus('saved · ' + fmtExpiry(expiresIn));
      startTick();
    } else if (r.status === 409) {
      const d = await r.json();
      pad.value = d.text;
      version   = d.version;
      setStatus('conflict — reloaded from server');
    } else {
      setStatus('save failed');
    }
  } catch { setStatus('save failed'); }
}

async function doClear() {
  if (!confirm('Clear the note?')) return;
  await fetch(clearURL, {method:'POST'});
  pad.value = ''; version = 0; expiresIn = 0;
  setStatus('cleared');
}

async function doCopy() {
  await navigator.clipboard.writeText(pad.value);
  const prev = status.textContent;
  setStatus('copied');
  setTimeout(() => setStatus(prev), 1500);
}

async function doCopyAndClear() {
  await navigator.clipboard.writeText(pad.value);
  await fetch(clearURL, {method:'POST'});
  pad.value = ''; version = 0; expiresIn = 0;
  setStatus('copied & cleared');
}

load();
</script>
</body>
</html>`
