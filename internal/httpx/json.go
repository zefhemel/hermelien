// Package httpx holds small HTTP helpers shared by the server packages.
package httpx

import (
	"encoding/json"
	"net/http"
)

// WriteJSON answers with status and v as JSON, uncacheable.
func WriteJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}
