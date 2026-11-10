package bridge

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
)

// maxBodyBytes bounds a request body. The largest legitimate one is a settings save.
const maxBodyBytes = 1 << 20

// apiError is a failure the caller is meant to read: its message reaches the user verbatim.
type apiError struct {
	status  int
	message string
}

func (e *apiError) Error() string { return e.message }

func badRequest(format string, args ...any) error {
	return &apiError{status: http.StatusBadRequest, message: fmt.Sprintf(format, args...)}
}

func notFound(format string, args ...any) error {
	return &apiError{status: http.StatusNotFound, message: fmt.Sprintf(format, args...)}
}

func serverError(format string, args ...any) error {
	return &apiError{status: http.StatusInternalServerError, message: fmt.Sprintf(format, args...)}
}

// errorBody is the JSON every failure carries. The renderer shows message when it's there.
type errorBody struct {
	Status  int    `json:"status"`
	Error   string `json:"error"`
	Message string `json:"message"`
}

func writeJSON(w http.ResponseWriter, status int, body any) error {
	content, err := json.Marshal(body)
	if err != nil {
		return err
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	// A failed write means the client has gone, so there's nobody left to report it to.
	w.Write(content)
	return nil
}

func writeFailure(w http.ResponseWriter, status int, message string) {
	content, err := json.Marshal(errorBody{Status: status, Error: http.StatusText(status), Message: message})
	if err != nil {
		http.Error(w, message, status)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	w.Write(content)
}

// handler is a route that reports failure by returning it.
type handler func(w http.ResponseWriter, r *http.Request) error

// route registers a handler. Only an apiError's message reaches the client: anything else is a bug or
// a broken disk, which is for the log.
func (s *Server) route(pattern string, h handler) {
	s.mux.HandleFunc(pattern, func(w http.ResponseWriter, r *http.Request) {
		err := h(w, r)
		if err == nil {
			return
		}
		var failure *apiError
		if errors.As(err, &failure) {
			writeFailure(w, failure.status, failure.message)
			return
		}
		if errors.Is(err, context.Canceled) {
			s.log.Debug("bridge: client left before the response", "path", r.URL.Path)
			return
		}
		s.log.Error("bridge: request failed", "path", r.URL.Path, "err", err)
		writeFailure(w, http.StatusInternalServerError, "internal error")
	})
}

// pathID reads the {id} of a route.
func pathID(r *http.Request) (int64, error) {
	raw := r.PathValue("id")
	id, err := strconv.ParseInt(raw, 10, 64)
	if err != nil {
		return 0, badRequest("invalid id: %s", raw)
	}
	return id, nil
}

// decodeBody parses a JSON request body into target.
func decodeBody(w http.ResponseWriter, r *http.Request, target any) error {
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxBodyBytes))
	if err := decoder.Decode(target); err != nil {
		if errors.Is(err, io.EOF) {
			return badRequest("a request body is required")
		}
		return badRequest("invalid request body: %v", err)
	}
	return nil
}

// optionalInt64 reads a numeric query parameter, nil when it's absent.
func optionalInt64(r *http.Request, name string) (*int64, error) {
	raw := r.URL.Query().Get(name)
	if raw == "" {
		return nil, nil
	}
	value, err := strconv.ParseInt(raw, 10, 64)
	if err != nil {
		return nil, badRequest("invalid %s: %s", name, raw)
	}
	return &value, nil
}

// nullable turns a blank string into a JSON null. The store reads NULL columns as blank.
func nullable(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}
