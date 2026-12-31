# Plan: End-to-End Unix Socket Path (`cnt-vnc-viewer` + CondaTainer `xfce4`)

## Goal

Eliminate all TCP ports on the compute node for an `xfce4` desktop session launched via CondaTainer (`helpers/xfce4`):

```text
Browser ──(CondaTainer proxy)──► gate HTTP socket (unix:{socket})
                                      │
                                      ▼
                                cnt-vnc-viewer
                                  │         ▲
       unix:$CNT_HELPER_TMPDIR/   │         │  unix:$CNT_HELPER_TMPDIR/
              vnc/rfb.sock        ▼         │        pulse/native
                                Xvnc     PulseAudio (spawned by viewer)
```

- **HTTP / WebSocket (`gate` → `cnt-vnc-viewer`):** Unix socket managed by `condatainer _helper gate`.
- **RFB / VNC (`cnt-vnc-viewer` → `Xvnc`):** Unix socket inside `$CNT_HELPER_TMPDIR`, with `-rfbport -1` and `-nolisten tcp`.
- **PulseAudio (desktop apps → `cnt-vnc-viewer`):** Already uses `unix:$CNT_HELPER_TMPDIR/pulse/native`.
- **Frontend:** No changes required (`buildWsUrl()` already resolves `ws/rfb` and `ws/audio` relative to `document.baseURI`, and `#URL_MODE: strip` is already set).

---

## Findings from Current Code & CondaTainer Docs

### `cnt-vnc-viewer`
- **VNC client side already works:** `dialVNC()` in [pkg/vncproxy/proxy.go](../pkg/vncproxy/proxy.go) already parses `unix:/path/to/socket` and calls `net.Dial("unix", address)`.
- **HTTP/HTTPS server side is TCP-only:** [pkg/server/server.go](../pkg/server/server.go) calls `ListenAndServe()` / `ListenAndServeTLS()`, so `-listen-http unix:/path` is not supported yet.
- **Minor config quirk:** `ParseDisplayFromVNCAddr()` in [pkg/config/config.go](../pkg/config/config.go) falls back to `10` for `unix:` paths (harmless when `-pulse-server` is passed explicitly, as `helpers/xfce4` already does, but worth returning early for `unix:` strings).

### CondaTainer (`docs.condatainer.org/advanced/custom_helper/`)
- CondaTainer explicitly recommends Unix sockets via **`condatainer _helper gate`**:
  > Use a socket when the app has the option, because other users of the node cannot connect to it.
- `{socket}` placeholder works inside longer arguments, e.g. `-listen-http "unix:{socket}"`.
- `gate` places `{socket}` in a directory only the owning user can open, waits until it accepts connections, reports ready, and stays in the foreground until the app exits.
- With `gate` + a `0600` socket, the app's own login/token is not required for node-local isolation.

### CondaTainer `helpers/xfce4`
- Currently starts `vncserver` with `-localhost -rfbport "$VNC_PORT" -securitytypes vnc` (loops `10..999` checking `/tmp/.X${i}-lock` and `_port_open "$VNC_PORT"`).
- Currently starts `cnt-vnc-viewer` in the background on `127.0.0.1:$CNT_HELPER_PORT` with `AUTH_TOKEN="$VIEWER_TOKEN"`, then calls `condatainer _helper ready --port "$CNT_HELPER_PORT"`.
- Already puts `XDG_RUNTIME_DIR`, glib schemas, and `PULSE_SERVER` under `$CNT_HELPER_TMPDIR` (node-local, auto-cleaned).

---

## Step 1: `cnt-vnc-viewer` Changes (this repo)

### 1.1 Add Unix socket listener support in `pkg/server/server.go`
- Add a helper:
  ```go
  // listen opens a TCP listener, or a Unix domain socket listener when addr
  // starts with "unix:". For Unix sockets it ensures the parent directory
  // exists, removes any stale socket file, and restricts mode to 0600.
  func listen(addr string) (net.Listener, string, error)
  ```
  - If `strings.HasPrefix(addr, "unix:")`:
    1. `sockPath := strings.TrimPrefix(addr, "unix:")`
    2. Validate `sockPath != ""`.
    3. `os.MkdirAll(filepath.Dir(sockPath), 0700)`
    4. `if err := os.Remove(sockPath); err != nil && !errors.Is(err, os.ErrNotExist) { return nil, "", err }`
    5. `ln, err := net.Listen("unix", sockPath)`
    6. `if err := os.Chmod(sockPath, 0600); err != nil { _ = ln.Close(); _ = os.Remove(sockPath); return nil, "", err }`
    7. Return `ln, sockPath, nil`.
  - Otherwise: `ln, err := net.Listen("tcp", addr)` and return `ln, "", err`.
- Store created socket paths (`unixSockets []string`) on `Server` so `Stop()` removes them after `Shutdown()`.
- In `Start()`:
  - Replace `s.httpServer.ListenAndServe()` with `listen(s.cfg.ListenHTTP)` + `s.httpServer.Serve(ln)`.
  - Replace `s.httpsServer.ListenAndServeTLS("", "")` with `listen(httpsAddr)` + `s.httpsServer.Serve(tls.NewListener(ln, tlsConfig))`.
  - Log `http+unix://<path>` (or `https+unix://<path>`) when listening on a Unix socket, instead of `http://unix:<path>`.
  - Open the listener synchronously in `Start()` (before spawning the goroutine) so bind/permission errors return immediately instead of racing the 100ms timer.

### 1.2 Update `pkg/config/config.go`
- Update flag help strings for `-listen-http` and `-listen-https` to note `'unix:/path'`.
- In `ParseDisplayFromVNCAddr()`, return `10` immediately when `strings.HasPrefix(addr, "unix:")` so paths ending in digits are never misinterpreted as display numbers.

### 1.3 Tests in `pkg/server/server_test.go`
- Test HTTP server listening on `unix:<tmpDir>/http.sock`:
  - GET `/api/health` over a custom `http.Client` dialing the Unix socket returns `200`.
  - Socket file permissions are `0600`.
  - Stale file at the socket path is replaced cleanly on start.
  - Socket file is removed on `Stop()`.

### 1.4 Documentation in `docs/configuration.md`
- Document `unix:/path` for `-listen-http`, `-listen-https`, and `-vnc-addr`.

### 1.5 Release
- Tag a new release (e.g. `v0.1.2`) so CondaTainer's `helpers/xfce4` can declare `#DEP: cnt-vnc-viewer min=0.1.2`.

---

## Step 2: CondaTainer `helpers/xfce4` Changes (in `condatainer/cnt`)

### 2.1 Switch to `rfbunixpath` (no RFB TCP port)
```bash
VNC_SOCK_DIR="$CNT_HELPER_TMPDIR/vnc"
mkdir -p "$VNC_SOCK_DIR"
chmod 700 "$VNC_SOCK_DIR"
VNC_SOCK="$VNC_SOCK_DIR/rfb.sock"
```
- Start TurboVNC with:
  ```bash
  vncserver ":${i}" \
      -geometry "$GEOMETRY" \
      -depth 24 \
      -nolisten tcp \
      -rfbport -1 \
      -rfbunixpath "$VNC_SOCK" \
      -rfbunixmode 0600 \
      -securitytypes none \
      -deferupdate 40 \
      -xstartup "$CNT_HELPER_STATE_DIR/xstartup"
  ```
- Remove `_port_open` and `VNC_PORT`. Keep the `10..999` `/tmp/.X${i}-lock` loop (Option A below).

### 2.2 Switch `cnt-vnc-viewer` to `condatainer _helper gate`
- Bump header: `#DEP: cnt-vnc-viewer min=0.1.2`.
- Use `trap cleanup SIGINT SIGTERM EXIT` (guard against double-run) so `vncserver -kill "$DISPLAY"` and X11 lock cleanup still run when `gate` finishes or exits on error.
- Replace the background launch + `ready` call with:
  ```bash
  condatainer _helper gate \
      --url-path "?autoconnect=true&scale=remote-resize" \
      -- \
      cnt-vnc-viewer \
      -listen-http "unix:{socket}" \
      -vnc-addr "unix:$VNC_SOCK" \
      -native-geometry "$GEOMETRY" \
      -pulse-spawn \
      -pulse-server "$PULSE_SERVER" \
      -log-file "$CNT_HELPER_STATE_DIR/cnt-vnc-viewer.log"
  ```
  - Make `gate` the last command so its exit code propagates cleanly to CondaTainer.

---

## Design Decisions to Confirm

1. **X11 `DISPLAY` handling:**
   - **Option A (Recommended — minimal risk):** Keep the `10..999` `/tmp/.X${i}-lock` loop (just drop `_port_open "$VNC_PORT"`). Zero TCP ports are opened, and no container `/tmp` bind changes are needed.
   - **Option B (Optional later):** Add `#BIND: $CNT_HELPER_TMPDIR/tmp:/tmp` to isolate `/tmp/.X11-unix/` per job and always use `DISPLAY=:1`. Requires checking that nothing inside the container or CondaTainer's `gate` expects host `/tmp` to be shared.
2. **VNC password & viewer auth token:**
   - **Recommended:** Disable both (`-securitytypes none` on `rfb.sock` mode `0600` in `$CNT_HELPER_TMPDIR`, and omit `AUTH_TOKEN` under `gate`). Matches CondaTainer's own `custom_helper` guidance and removes secrets from the URL query string.
   - **Alternative:** Keep `VNC_PASSWD` (`-securitytypes vnc`) as defense-in-depth if preferred.
3. **HTTPS Unix socket:**
   - Supporting `unix:` on `-listen-https` uses the same `listen()` helper, so it comes essentially for free even though `gate` only uses `-listen-http`.
