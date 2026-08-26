# golinks

Type `go/calendar` in any browser, land on Google Calendar. A ~250-line Go binary
that runs in the background on macOS. No dependencies, no Docker, no cloud.

```
go/calendar            → https://calendar.google.com
go/gh/myrepo           → https://github.com/you/myrepo
go/gh/myrepo/pull/42   → https://github.com/you/myrepo/pull/42
go/                    → the UI, to add and edit links
```

## Install

```sh
./install.sh
```

Run it as yourself — it builds the binary first, then re-runs itself with `sudo`
for the three privileged steps (see below). It prints what it does at each stage.

Then open <http://go/> and add a link.

### Presets

`presets/*.json` are starter link packs. Pass one as a flag to seed `links.json`
during install:

```sh
./install.sh --ucsd          # or: ./install.sh --preset ucsd
```

That gets you `go/tss` → sis.ucsd.edu, `go/canvas` → canvas.ucsd.edu, plus
webreg, tritonlink, blink, capes, gradescope and friends — see
[`presets/ucsd.json`](presets/ucsd.json) for the full list.

There is a preset for every UC and Cal State campus, plus Northwestern. Each has
the campus LMS under both `canvas` and its local name (`go/bcourses`,
`go/bruinlearn`, `go/catcourses`, `go/beachboard`, `go/ilearn`…), the student
portal under `my` and `portal`, and the usual `catalog` / `library` /
`registrar` / `map` / `housing` / `it` / `jobs` / `home`, plus campus-specific
extras (`go/gold`, `go/websoc`, `go/soc`, `go/pisa`, `go/caesar`, `go/rweb`).

| | |
|---|---|
| **UC** | `berkeley` `ucla` `ucsd` `ucsb` `uci` `ucdavis` `ucr` `ucsc` `ucmerced` `ucsf` |
| **CSU** | `csub` `csuci` `csuchico` `csudh` `csueastbay` `fresnostate` `fullerton` `humboldt` `csulb` `calstatela` `csum` `csumb` `csun` `cpp` `csus` `csusb` `sdsu` `sfsu` `sjsu` `calpoly` `csusm` `sonoma` `csustan` |
| **Other** | `northwestern` |

`./install.sh --help` lists whatever is in `presets/`. Every URL in every preset
was checked against the live site before it shipped, but campuses do rename
things — a dead one is a one-line fix in the JSON, or an edit at <http://go/>.

Merging is additive and safe to re-run: shortcuts you already have keep their
targets and the installer says which ones it left alone. `--force` lets the
preset overwrite them instead. Adding your own preset is just dropping another
JSON file in `presets/` — same shape as `links.json`.

You can also merge into an existing install at any time:

```sh
golinks -links ~/.config/golinks/links.json -merge presets/ucsd.json
```

The daemon picks up the new links on the next request; no restart.

To remove everything: `./uninstall.sh` (your links survive at
`~/.config/golinks/links.json`).

## How it works

Three moving parts, and that's the whole system:

**1. `/etc/hosts` gets one line: `127.0.0.1 go`**

This is what makes the bare word `go` resolve at all. Without it your browser
treats `go/calendar` as a search query. With it, `go` is a hostname pointing at
your own machine.

**2. A Go binary listens on `127.0.0.1:80`**

Port 80 so you don't have to type `go:8080/calendar`. Binding a port below 1024
requires root, which is why the daemon runs as root. It binds **loopback only**,
so nothing on your network — coffee shop wifi included — can reach it.

The server does one thing: look up the path in a map, return a `302` redirect.
That's a sub-millisecond map lookup and a header write. It never touches the
network, and it doesn't matter whether you're online.

**3. A LaunchDaemon starts it at boot**

`/Library/LaunchDaemons/com.golinks.plist`, with `RunAtLoad` and `KeepAlive`, so
it starts before you log in and restarts if it ever crashes. No terminal window,
no login item, no menu bar icon. Logs go to `/var/log/golinks.log`.

### Resolution rules

Links live in `~/.config/golinks/links.json` — a flat JSON object, shortcut to
URL. Lookup is **longest-prefix**: for `go/gh/foo/bar` the server tries
`gh/foo/bar`, then `gh/foo`, then `gh`, and takes the first match. Whatever path
is left over gets spliced into the target:

```json
{
  "calendar": "https://calendar.google.com",
  "gh":       "https://github.com/you/{*}",
  "jira":     "https://you.atlassian.net/browse/{*}",
  "drive":    "https://drive.google.com"
}
```

- **`{*}`** is replaced by the leftover path. `go/gh/myrepo/pull/42` →
  `https://github.com/you/myrepo/pull/42`. Nesting to any depth works, because
  the whole remainder goes in.
- **`{*upper}` / `{*lower}`** fold the case first, for sites whose paths care.
  `catalog` → `https://catalog.ucsd.edu/courses/{*upper}.html` makes
  `go/catalog/cse` land on `/courses/CSE.html`, which is the page —
  `/courses/cse.html` is a 404.
- **No `{*}`?** The leftover is appended. `go/drive/folder/abc` →
  `https://drive.google.com/folder/abc`.
- **A template with nothing left over** falls back to the site root, since the
  template itself isn't a destination: bare `go/catalog` → `catalog.ucsd.edu`.
- **Query strings pass through.** `go/gh/repo?tab=readme` keeps `?tab=readme`.
- **Shortcuts are case-insensitive.** `go/GH` and `go/gh` are the same link.
- **Nothing matched?** You get the UI with the name pre-filled, so a missing
  link is one click from existing.

### Editing links

Two equivalent ways, and they stay in sync:

- **The UI at <http://go/>** — add, edit, delete, filter. Writes `links.json`.
- **The file itself** — `~/.config/golinks/links.json` in any editor. The server
  stats the file on each request and reloads when the timestamp changes, so
  edits take effect immediately. No restart.

If you save invalid JSON by hand, the server logs a parse error and keeps
serving the last good version rather than dropping all your links.

## Browser notes

**Chrome, Brave, Edge, Safari** work as-is. Because there's a slash in
`go/calendar`, they treat it as a URL rather than a search, and the `/etc/hosts`
entry satisfies their "does this single-word host actually resolve?" check.

**Firefox** needs one flip: `about:config` →
`browser.fixup.dns_first_for_single_words` → `true`.

**Brave with HTTPS-by-Default set to Strict** will try `https://go/calendar`,
fail, and never reach the server. Either use Standard mode (which falls back to
http for hosts with no https) or add a `go` exception. If `go/` works in Safari
but not Brave, this is why.

## Troubleshooting

```sh
curl http://127.0.0.1/_health            # "ok" if the daemon is up
tail -f /var/log/golinks.log             # startup errors, JSON parse failures
sudo launchctl kickstart -k system/com.golinks   # restart it
sudo launchctl print system/com.golinks  # is it loaded? last exit code?
```

**`go/` searches instead of navigating** — the hosts entry didn't take. Check
`grep go /etc/hosts`, then `sudo dscacheutil -flushcache`.

**Connection refused** — daemon isn't running, or something else holds port 80.
`sudo lsof -iTCP:80 -sTCP:LISTEN` to find out which.

**A link goes somewhere stale** — redirects are `302`, not `301`, specifically so
browsers don't cache them permanently. If one sticks anyway, hard-reload it.

## Files

| Path | What |
|---|---|
| `/usr/local/bin/golinks` | the binary |
| `~/.config/golinks/links.json` | your links (survives uninstall) |
| `/Library/LaunchDaemons/com.golinks.plist` | boot config |
| `/var/log/golinks.log` | logs |
| `/etc/hosts` | the `127.0.0.1 go` line |

## Running it without installing

```sh
go build -o golinks . && ./golinks -addr 127.0.0.1:8087 -links ./links.json
```

Then hit `http://127.0.0.1:8087/calendar`. Useful for trying changes without
touching the installed daemon.
