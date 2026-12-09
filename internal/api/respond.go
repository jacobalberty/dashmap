package api

import (
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"

	"github.com/jackc/pgx/v5"
)

// Error codes used in the response envelope.
const (
	codeBadRequest  = "bad_request"
	codeNotFound    = "not_found"
	codeCarNotFound = "car_not_found"
	codeInternal    = "internal"
)

type errBody struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

// envelope is the uniform JSON response shape: { data, meta?, error }.
type envelope struct {
	Data  any      `json:"data"`
	Meta  any      `json:"meta,omitempty"`
	Error *errBody `json:"error"`
}

func writeJSON(w http.ResponseWriter, status int, data, meta any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	if err := json.NewEncoder(w).Encode(envelope{Data: data, Meta: meta}); err != nil {
		slog.Error("api: encode response", "err", err)
	}
}

func writeErr(w http.ResponseWriter, status int, code, msg string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	if err := json.NewEncoder(w).Encode(envelope{Error: &errBody{Code: code, Message: msg}}); err != nil {
		slog.Error("api: encode error response", "err", err)
	}
}

// writeQueryErr answers a failed lookup: pgx.ErrNoRows is a 404 with
// notFoundMsg, anything else a 500.
func writeQueryErr(w http.ResponseWriter, err error, notFoundMsg string) {
	if errors.Is(err, pgx.ErrNoRows) {
		writeErr(w, http.StatusNotFound, codeNotFound, notFoundMsg)
		return
	}
	writeErr(w, http.StatusInternalServerError, codeInternal, "database error")
}
