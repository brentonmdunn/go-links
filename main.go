// golinks — a tiny local redirect server, so go/calendar lands on Google Calendar.
//
// Resolution: longest-prefix match against links.json, so "gh/foo/bar" tries
// "gh/foo/bar", then "gh/foo", then "gh". Whatever is left over is spliced into
// the target at {*}, or appended to it if the target has no placeholder.
package main

import (
	"encoding/json"
	"flag"
	"html"
	"log"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"syscall"
	"time"
)

type store struct {
	mu    sync.RWMutex
	path  string
	links map[string]string
	mtime time.Time
}

// reload re-reads links.json when it has changed on disk, so hand-edits take
// effect without a restart. A stat per request is cheap enough to not bother
// with a file watcher.
func (s *store) reload() {
	fi, err := os.Stat(s.path)
	if err != nil {
		return
	}
	s.mu.RLock()
	fresh := fi.ModTime().Equal(s.mtime)
	s.mu.RUnlock()
	if fresh {
		return
	}

	b, err := os.ReadFile(s.path)
	if err != nil {
		log.Printf("read %s: %v", s.path, err)
		return
	}
	m := map[string]string{}
	if err := json.Unmarshal(b, &m); err != nil {
		log.Printf("parse %s: %v (keeping previous links)", s.path, err)
		return
	}
	// Targets from disk get the same scheme check as targets from the form.
	// links.json is meant to be hand-editable, so it is untrusted input: without
	// this, a "javascript:" entry becomes both an href on the index page and a
	// Location header on redirect.
	norm := make(map[string]string, len(m))
	for k, v := range m {
		t, ok := normalizeTarget(strings.TrimSpace(v))
		if !ok {
			log.Printf("%s: dropping %q — %q is not an http(s) URL", s.path, k, v)
			continue
		}
		norm[normalize(k)] = t
	}

	s.mu.Lock()
	s.links, s.mtime = norm, fi.ModTime()
	s.mu.Unlock()
}

func (s *store) save() error {
	s.mu.RLock()
	b, err := json.MarshalIndent(s.links, "", "  ")
	s.mu.RUnlock()
	if err != nil {
		return err
	}
	b = append(b, '\n')

	// Write via temp file + rename so a crash can't leave a truncated links.json.
	// The temp name has to be unique: with a single shared "links.json.tmp",
	// two concurrent saves interleave one's write with the other's rename and
	// land corrupt JSON on disk.
	dir := filepath.Dir(s.path)
	f, err := os.CreateTemp(dir, ".links-*.json")
	if err != nil {
		return err
	}
	tmp := f.Name()
	defer os.Remove(tmp) // no-op once the rename below succeeds
	if _, err := f.Write(b); err != nil {
		f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	// The daemon runs as root, so a root-owned 0644 file would be un-editable by
	// the human who owns the config. Hand ownership back instead of granting
	// world-write — 0666 let any account on the machine rewrite the link table.
	if uid, gid, ok := owner(s.path, dir); ok {
		os.Chown(tmp, uid, gid)
	}
	if err := os.Chmod(tmp, 0o644); err != nil {
		return err
	}
	if err := os.Rename(tmp, s.path); err != nil {
		return err
	}

	if fi, err := os.Stat(s.path); err == nil {
		s.mu.Lock()
		s.mtime = fi.ModTime()
		s.mu.Unlock()
	}
	return nil
}

// owner reports the uid/gid that should own links.json: whoever owns it now,
// falling back to the owner of its directory the first time it is created.
func owner(path, dir string) (int, int, bool) {
	for _, p := range []string{path, dir} {
		fi, err := os.Stat(p)
		if err != nil {
			continue
		}
		if st, ok := fi.Sys().(*syscall.Stat_t); ok {
			return int(st.Uid), int(st.Gid), true
		}
	}
	return 0, 0, false
}

// mergeFile folds a preset file (same shape as links.json) into the store and
// writes it back. Existing shortcuts win unless force is set, so re-running the
// installer with a preset never clobbers links you have edited yourself.
func (s *store) mergeFile(path string, force bool) error {
	b, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	m := map[string]string{}
	if err := json.Unmarshal(b, &m); err != nil {
		return err
	}

	names := make([]string, 0, len(m))
	for k := range m {
		names = append(names, k)
	}
	sort.Strings(names)

	var added, kept int
	s.mu.Lock()
	for _, raw := range names {
		k := normalize(raw)
		if k == "" || strings.HasPrefix(k, "_") {
			log.Printf("%s: skipping %q — not a usable shortcut", path, raw)
			continue
		}
		t, ok := normalizeTarget(strings.TrimSpace(m[raw]))
		if !ok {
			log.Printf("%s: skipping %q — %q is not an http(s) URL", path, raw, m[raw])
			continue
		}
		if cur, exists := s.links[k]; exists && !force {
			if cur != t {
				kept++
				log.Printf("keeping go/%s → %s (preset wanted %s; -force to overwrite)", k, cur, t)
			}
			continue
		}
		s.links[k] = t
		added++
	}
	s.mu.Unlock()

	if err := s.save(); err != nil {
		return err
	}
	log.Printf("merged %s: %d set, %d left alone", path, added, kept)
	return nil
}

func normalize(k string) string {
	return strings.Trim(strings.ToLower(strings.TrimSpace(k)), "/")
}

// resolve finds the target for a request path, or reports that nothing matched.
func (s *store) resolve(escPath, rawQuery string) (string, bool) {
	escPath = strings.Trim(escPath, "/")
	if escPath == "" {
		return "", false
	}
	escSegs := strings.Split(escPath, "/")

	s.mu.RLock()
	defer s.mu.RUnlock()

	for i := len(escSegs); i > 0; i-- {
		key := normalize(strings.Join(escSegs[:i], "/"))
		target, ok := s.links[key]
		if !ok {
			continue
		}
		target = expand(target, strings.Join(escSegs[i:], "/"))
		if rawQuery != "" {
			sep := "?"
			if strings.Contains(target, "?") {
				sep = "&"
			}
			target += sep + rawQuery
		}
		return target, true
	}
	return "", false
}

// placeholder matches {*} and its case-folding variants {*upper} / {*lower}.
// Case matters on the far end more often than you would like:
// catalog.ucsd.edu/courses/CSE.html is a page, /courses/cse.html is a 404, so
// go/catalog/cse has to uppercase the leftover on its way into the target.
var placeholder = regexp.MustCompile(`\{\*(upper|lower)?\}`)

// expand splices the leftover path into a target. With no placeholder the
// leftover is appended instead.
func expand(target, rest string) string {
	loc := placeholder.FindStringIndex(target)
	if loc == nil {
		if rest == "" {
			return target
		}
		return strings.TrimRight(target, "/") + "/" + rest
	}
	// Nothing left over: a template is not a destination. Splicing "" in would
	// build .../courses/.html, and truncating at the placeholder can land on a
	// directory the site refuses to list, so fall back to the site root.
	if rest == "" {
		if u, err := url.Parse(target); err == nil && u.Scheme != "" && u.Host != "" {
			return u.Scheme + "://" + u.Host
		}
		return target[:loc[0]]
	}
	return placeholder.ReplaceAllStringFunc(target, func(m string) string {
		switch m {
		case "{*upper}":
			return strings.ToUpper(rest)
		case "{*lower}":
			return strings.ToLower(rest)
		}
		return rest
	})
}

// normalizeTarget lets you type "github.com/you" and get https:// for free,
// while keeping javascript: and data: URLs out of the table — every entry
// becomes an href on the index page.
func normalizeTarget(t string) (string, bool) {
	if strings.Contains(t, "://") {
		l := strings.ToLower(t)
		return t, strings.HasPrefix(l, "http://") || strings.HasPrefix(l, "https://")
	}
	// A colon before the first slash is either a scheme we refuse to store
	// ("javascript:alert(1)") or a port we should keep ("localhost:8080/x").
	slash := strings.IndexByte(t, '/')
	if colon := strings.IndexByte(t, ':'); colon >= 0 && (slash < 0 || colon < slash) {
		port := t[colon+1:]
		if slash >= 0 {
			port = t[colon+1 : slash]
		}
		if port == "" || strings.TrimLeft(port, "0123456789") != "" {
			return t, false
		}
	}
	return "https://" + t, true
}

// allowedHosts are the names this server answers to. Binding to 127.0.0.1 is
// not a boundary against a browser: an attacker's domain can resolve to
// 127.0.0.1 (DNS rebinding) and then read and write the link table as
// same-origin. Checking Host is what actually stops that.
var allowedHosts = map[string]bool{
	"go": true, "localhost": true, "127.0.0.1": true, "::1": true, "": true,
}

func hostAllowed(h string) bool {
	if host, _, err := net.SplitHostPort(h); err == nil {
		h = host
	}
	return allowedHosts[strings.ToLower(strings.Trim(h, "[]"))]
}

// sameOrigin guards the state-changing endpoints. A form POST is a CORS
// "simple request" that needs no preflight, so without this check any page you
// happen to visit can submit to http://go/_save and silently repoint a
// shortcut at a phishing page. An absent Origin means a non-browser client
// (curl); browsers attach one to every cross-origin form POST.
func sameOrigin(r *http.Request) bool {
	o := r.Header.Get("Origin")
	if o == "" {
		return true
	}
	u, err := url.Parse(o)
	if err != nil {
		return false
	}
	return hostAllowed(u.Host)
}

func (s *store) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if !hostAllowed(r.Host) {
		http.Error(w, "unrecognized Host", http.StatusForbidden)
		return
	}
	s.reload()

	switch r.URL.Path {
	case "/favicon.ico":
		http.NotFound(w, r)
		return
	case "/_save":
		s.handleSave(w, r)
		return
	case "/_delete":
		s.handleDelete(w, r)
		return
	case "/_health":
		w.Write([]byte("ok"))
		return
	case "/":
		s.index(w, http.StatusOK, "", "")
		return
	}

	if target, ok := s.resolve(r.URL.EscapedPath(), r.URL.RawQuery); ok {
		// 302, not 301: browsers cache 301s aggressively and you would be stuck
		// with an old target long after editing links.json.
		http.Redirect(w, r, target, http.StatusFound)
		return
	}

	s.index(w, http.StatusNotFound, normalize(r.URL.Path), "")
}

func (s *store) handleSave(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Redirect(w, r, "/", http.StatusSeeOther)
		return
	}
	if !sameOrigin(r) {
		http.Error(w, "cross-origin request refused", http.StatusForbidden)
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 64<<10)
	name := normalize(r.FormValue("name"))
	target := strings.TrimSpace(r.FormValue("url"))

	if name == "" || target == "" {
		s.index(w, http.StatusBadRequest, name, "Both a shortcut and a destination are required.")
		return
	}
	if strings.HasPrefix(name, "_") {
		s.index(w, http.StatusBadRequest, name, "Shortcuts starting with _ are reserved.")
		return
	}
	target, ok := normalizeTarget(target)
	if !ok {
		s.index(w, http.StatusBadRequest, name, "Destination must be an http:// or https:// URL.")
		return
	}

	s.mu.Lock()
	s.links[name] = target
	s.mu.Unlock()

	if err := s.save(); err != nil {
		// Detail goes to the log, not to the page: the response is reachable
		// cross-origin in ways the error text need not be.
		log.Printf("save %s: %v", s.path, err)
		s.index(w, http.StatusInternalServerError, name, "Could not save links. Check the log.")
		return
	}
	http.Redirect(w, r, "/", http.StatusSeeOther)
}

func (s *store) handleDelete(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Redirect(w, r, "/", http.StatusSeeOther)
		return
	}
	if !sameOrigin(r) {
		http.Error(w, "cross-origin request refused", http.StatusForbidden)
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 64<<10)
	s.mu.Lock()
	delete(s.links, normalize(r.FormValue("name")))
	s.mu.Unlock()

	if err := s.save(); err != nil {
		log.Printf("save %s: %v", s.path, err)
		s.index(w, http.StatusInternalServerError, "", "Could not save links. Check the log.")
		return
	}
	http.Redirect(w, r, "/", http.StatusSeeOther)
}

func esc(s string) string { return html.EscapeString(s) }

// index renders the whole UI. prefill seeds the shortcut box (used by the
// not-found page so a missing link is one click from existing).
func (s *store) index(w http.ResponseWriter, status int, prefill, errMsg string) {
	// Copy keys *and* values under the lock. Keeping only the map reference and
	// reading it after RUnlock races with the writes in handleSave/handleDelete,
	// and Go turns a concurrent map read/write into an unrecoverable fatal error.
	s.mu.RLock()
	names := make([]string, 0, len(s.links))
	links := make(map[string]string, len(s.links))
	for k, v := range s.links {
		names = append(names, k)
		links[k] = v
	}
	sort.Strings(names)
	s.mu.RUnlock()

	var b strings.Builder
	b.WriteString(`<!doctype html><meta charset=utf-8>
<meta name=viewport content="width=device-width,initial-scale=1">
<title>go/</title><style>` + css + `</style>
<h1>go<span>/</span></h1>`)

	if errMsg != "" {
		b.WriteString(`<p class=err>` + esc(errMsg) + `</p>`)
	}
	if prefill != "" && errMsg == "" {
		b.WriteString(`<p class=err>go/` + esc(prefill) + ` isn't a link yet. Point it somewhere:</p>`)
	}

	b.WriteString(`<form method=post action=/_save class=add>
<span class=pre>go/</span>
<input name=name placeholder=calendar autocomplete=off spellcheck=false value="` + esc(prefill) + `" required>
<input name=url type=text placeholder="https://calendar.google.com" autocomplete=off spellcheck=false required>
<button>Save</button></form>
<p class=hint>Use <code>{*}</code> for the rest of the path — <code>gh</code> &rarr; <code>https://github.com/you/{*}</code> makes <code>go/gh/myrepo</code> work. Without <code>{*}</code> the leftover path is appended. <code>{*upper}</code> and <code>{*lower}</code> fold the case first, for sites that care.</p>`)

	if len(names) == 0 {
		b.WriteString(`<p class=empty>No links yet.</p>`)
	} else {
		b.WriteString(`<input id=filter placeholder="Filter…" autocomplete=off><table>`)
		for _, n := range names {
			t := links[n]
			b.WriteString(`<tr><td class=k><a href="/` + esc(n) + `">go/` + esc(n) + `</a></td>` +
				`<td class=v><a href="` + esc(t) + `">` + esc(t) + `</a></td>` +
				`<td class=a><button type=button class=edit data-n="` + esc(n) + `" data-u="` + esc(t) + `">edit</button>` +
				`<form method=post action=/_delete onsubmit="return confirm('Delete go/` + esc(n) + `?')">` +
				`<input type=hidden name=name value="` + esc(n) + `"><button class=del>delete</button></form></td></tr>`)
		}
		b.WriteString(`</table>`)
	}

	b.WriteString(`<script>` + js + `</script>`)

	// Headers must be set before WriteHeader — the not-found path used to call
	// WriteHeader first, which silently dropped everything set here.
	h := w.Header()
	h.Set("Content-Type", "text/html; charset=utf-8")
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Referrer-Policy", "no-referrer")
	h.Set("Content-Security-Policy",
		"default-src 'none'; style-src 'unsafe-inline'; script-src 'unsafe-inline'; form-action 'self'; frame-ancestors 'none'")
	w.WriteHeader(status)
	w.Write([]byte(b.String()))
}

const css = `:root{--bg:#fff;--fg:#111;--dim:#6b7280;--line:#e5e7eb;--acc:#2563eb;--errbg:#fef2f2;--errfg:#b91c1c}
@media(prefers-color-scheme:dark){:root{--bg:#0e0f11;--fg:#e8e8ea;--dim:#9096a0;--line:#26282d;--acc:#7aa2f7;--errbg:#2a1416;--errfg:#f7a3a3}}
*{box-sizing:border-box}
body{background:var(--bg);color:var(--fg);font:15px/1.5 ui-sans-serif,-apple-system,system-ui,sans-serif;max-width:820px;margin:0 auto;padding:40px 20px 80px}
h1{font-size:30px;margin:0 0 24px;letter-spacing:-.02em}h1 span{color:var(--dim)}
code{font:13px ui-monospace,SFMono-Regular,Menlo,monospace;background:var(--line);padding:1px 5px;border-radius:4px}
.add{display:flex;gap:8px;align-items:center;flex-wrap:wrap}
.pre{color:var(--dim);font:14px ui-monospace,Menlo,monospace}
input{background:var(--bg);color:var(--fg);border:1px solid var(--line);border-radius:7px;padding:9px 11px;font:14px ui-sans-serif,system-ui,sans-serif}
input:focus{outline:2px solid var(--acc);outline-offset:-1px}
.add input[name=name]{width:150px}.add input[name=url]{flex:1;min-width:240px}
button{background:var(--acc);color:#fff;border:0;border-radius:7px;padding:9px 16px;font:500 14px ui-sans-serif,system-ui,sans-serif;cursor:pointer}
button:hover{opacity:.88}
.hint{color:var(--dim);font-size:13px;margin:12px 0 28px}
.err{background:var(--errbg);color:var(--errfg);padding:10px 13px;border-radius:7px;font-size:14px;margin:0 0 18px}
.empty{color:var(--dim);margin-top:28px}
#filter{width:100%;margin:0 0 10px}
table{width:100%;border-collapse:collapse}
tr{border-top:1px solid var(--line)}
td{padding:9px 8px 9px 0;vertical-align:middle}
.k{white-space:nowrap;font:13px ui-monospace,Menlo,monospace}
.k a{color:var(--fg);text-decoration:none}.k a:hover{color:var(--acc)}
.v{width:100%}
.v a{color:var(--dim);font-size:13px;text-decoration:none;word-break:break-all}
.v a:hover{color:var(--acc)}
.a{white-space:nowrap;text-align:right}
.a form{display:inline}
.a button{background:none;color:var(--dim);padding:4px 7px;font-size:13px}
.a button:hover{color:var(--acc);opacity:1}
.a .del:hover{color:#ef4444}`

const js = `document.querySelectorAll('.edit').forEach(function(b){b.onclick=function(){
var f=document.querySelector('.add');
f.name.value=b.dataset.n;f.url.value=b.dataset.u;f.url.focus();
window.scrollTo({top:0,behavior:'smooth'});};});
var q=document.getElementById('filter');
if(q)q.oninput=function(){var t=q.value.toLowerCase();
document.querySelectorAll('table tr').forEach(function(r){
r.style.display=r.textContent.toLowerCase().indexOf(t)>-1?'':'none';});};`

func main() {
	addr := flag.String("addr", "127.0.0.1:80", "listen address (loopback only by default)")
	def := filepath.Join(os.Getenv("HOME"), ".config", "golinks", "links.json")
	path := flag.String("links", def, "path to links.json")
	merge := flag.String("merge", "", "merge a preset file into links.json and exit (existing shortcuts win)")
	force := flag.Bool("force", false, "with -merge, let the preset overwrite existing shortcuts")
	flag.Parse()

	s := &store{path: *path, links: map[string]string{}}
	if _, err := os.Stat(*path); os.IsNotExist(err) {
		os.MkdirAll(filepath.Dir(*path), 0o755)
		if err := s.save(); err != nil {
			log.Fatalf("create %s: %v", *path, err)
		}
	}
	s.reload()

	if *merge != "" {
		if err := s.mergeFile(*merge, *force); err != nil {
			log.Fatalf("merge %s: %v", *merge, err)
		}
		return
	}

	srv := &http.Server{
		Addr:              *addr,
		Handler:           s,
		ReadHeaderTimeout: 5 * time.Second,
		WriteTimeout:      10 * time.Second,
		IdleTimeout:       60 * time.Second,
	}
	log.Printf("golinks on %s using %s (%d links)", *addr, *path, len(s.links))
	log.Fatal(srv.ListenAndServe())
}
