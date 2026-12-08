package update

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"time"
)

const upgradeTimeout = 5 * time.Minute

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

// ServeStatus answers GET with c.Status().
func (c *Checker) ServeStatus(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, c.Status())
}

// UpgradeResult is the answer to a successful POST upgrade.
type UpgradeResult struct {
	Version string `json:"version"`
}

// ServeUpgrade answers POST (?force=1 to install even when not newer):
// installs the release and answers 200 {version} once the binary is
// replaced; OnInstalled then restarts the process. Errors answer
// {"error": "..."}: 409 when up to date or already upgrading, 404 without a
// release for this platform, 502 otherwise.
func (c *Checker) ServeUpgrade(w http.ResponseWriter, r *http.Request) {
	force := r.URL.Query().Get("force") == "1"
	ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), upgradeTimeout)
	defer cancel()
	rel, err := c.install(ctx, force)
	switch {
	case errors.Is(err, ErrUpToDate):
		writeJSON(w, http.StatusConflict, map[string]string{"error": "Hermelien is already up to date."})
	case errors.Is(err, ErrBusy):
		writeJSON(w, http.StatusConflict, map[string]string{"error": "An update is already being installed."})
	case errors.Is(err, ErrNoRelease):
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "There's no release build for this platform."})
	case err != nil:
		writeJSON(w, http.StatusBadGateway, map[string]string{"error": "The update failed: " + err.Error()})
	default:
		writeJSON(w, http.StatusOK, UpgradeResult{Version: rel.Version})
		if f, ok := w.(http.Flusher); ok {
			f.Flush()
		}
		// Restart after the response is out, so it isn't cut off.
		if c.OnInstalled != nil {
			go func() {
				time.Sleep(200 * time.Millisecond)
				c.OnInstalled(rel)
			}()
		}
	}
}
