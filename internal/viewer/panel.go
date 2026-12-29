package viewer

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"time"
)

// Panel is the setup and settings side of the app window. The viewer only serves its pages and
// forwards the page's operations; what they do (install, pair, uninstall, ...) lives in the
// program that owns the Viewer, which implements this interface.
type Panel interface {
	// State is the JSON document the settings page renders.
	State(ctx context.Context) (any, error)
	// Do runs one operation of the page; body is the request's JSON (possibly empty).
	Do(ctx context.Context, op string, body json.RawMessage) (any, error)
}

// SetupURL is the address that opens the setup page (it carries the one-time token like URL does).
func (v *Viewer) SetupURL() string {
	return fmt.Sprintf("http://127.0.0.1:%d/?t=%s&p=setup", v.port, v.token)
}

func (v *Viewer) handlePanelState(w http.ResponseWriter, r *http.Request) {
	st, err := v.opt.Panel.State(r.Context())
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, st)
}

func (v *Viewer) handlePanelOp(w http.ResponseWriter, r *http.Request) {
	op := r.PathValue("op")
	body := json.RawMessage("{}")
	if r.ContentLength != 0 {
		var raw json.RawMessage
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10)).Decode(&raw); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "geçersiz JSON"})
			return
		}
		if len(raw) > 0 {
			body = raw
		}
	}
	res, err := v.opt.Panel.Do(r.Context(), op, body)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	if res == nil {
		res = map[string]bool{"ok": true}
	}
	writeJSON(w, http.StatusOK, res)
}

// handlePanelEvents is a heartbeat stream: while the settings page is open it counts as a
// connected window (so the app does not end), without starting the screen loop.
func (v *Viewer) handlePanelEvents(w http.ResponseWriter, r *http.Request) {
	fl, ok := w.(http.Flusher)
	if !ok {
		http.Error(w, "akış desteklenmiyor", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Accel-Buffering", "no")
	v.mu.Lock()
	v.panelConns++
	v.mu.Unlock()
	defer func() {
		v.mu.Lock()
		v.panelConns--
		v.mu.Unlock()
	}()
	fmt.Fprint(w, "retry: 1500\n: open\n\n")
	fl.Flush()
	beat := time.NewTicker(10 * time.Second)
	defer beat.Stop()
	for {
		select {
		case <-r.Context().Done():
			return
		case <-beat.C:
			if _, err := fmt.Fprint(w, ": ping\n\n"); err != nil {
				return
			}
			fl.Flush()
		}
	}
}
