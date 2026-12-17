package httpapi

import (
	"encoding/json"
	"io"
	"net/http"
)

// The actor is provided only by the authenticated private chat scope. A
// pairing request must not select a user, a region or a save from the body.
func decodeLinkBody(w http.ResponseWriter, r *http.Request, target any) bool {
	d := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1024))
	d.DisallowUnknownFields()
	if d.Decode(target) != nil || d.Decode(new(any)) != io.EOF {
		writeJSONError(w, http.StatusBadRequest, "invalid_body", "invalid binding link request")
		return false
	}
	return true
}

func (s *Server) handleStartBindingLink(w http.ResponseWriter, r *http.Request) {
	var body *struct{}
	if !decodeLinkBody(w, r, &body) {
		return
	}
	if body == nil {
		writeJSONError(w, http.StatusBadRequest, "invalid_body", "expected an empty object")
		return
	}
	invite, err := s.svc.StartBindingLink(r.Context())
	if err != nil {
		writeError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, invite)
}

func (s *Server) handleBindingLinkStatus(w http.ResponseWriter, r *http.Request) {
	var input struct {
		Ticket string `json:"ticket"`
	}
	if !decodeLinkBody(w, r, &input) {
		return
	}
	status, err := s.svc.BindingLinkStatus(r.Context(), input.Ticket)
	if err != nil {
		writeError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, status)
}
