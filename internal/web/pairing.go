package web

import (
	"encoding/json"
	"errors"
	"net/http"

	"lanshare/internal/protocol"
	"lanshare/internal/secure"
	"lanshare/internal/transfer"
)

func (s *Server) handleStartPairing(w http.ResponseWriter, r *http.Request) {
	var req protocol.PairRequest
	if !readSmallJSON(w, r, &req) {
		return
	}
	if req.PeerID == "" {
		writeAPIError(w, http.StatusBadRequest, "BAD_REQUEST", "peer_id is required")
		return
	}
	p, err := s.backend.StartPairing(r.Context(), req.PeerID)
	switch {
	case errors.Is(err, transfer.ErrPairingBusy):
		writeAPIError(w, http.StatusConflict, "PAIRING_BUSY", err.Error())
	case err != nil:
		writeAPIError(w, http.StatusBadGateway, "PAIRING_FAILED", err.Error())
	default:
		writeJSON(w, http.StatusCreated, p)
	}
}

func (s *Server) handleAnswerPairing(w http.ResponseWriter, r *http.Request) {
	var req protocol.PairAnswerRequest
	if !readSmallJSON(w, r, &req) {
		return
	}
	if err := s.backend.AnswerPairing(r.PathValue("id"), req.Match); err != nil {
		writeAPIError(w, http.StatusNotFound, "PAIRING_NOT_FOUND", err.Error())
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) handleUpdateTrusted(w http.ResponseWriter, r *http.Request) {
	var req protocol.TrustedUpdateRequest
	if !readSmallJSON(w, r, &req) {
		return
	}
	if req.AutoAccept == nil {
		writeAPIError(w, http.StatusBadRequest, "BAD_REQUEST", "auto_accept is required")
		return
	}
	s.writeTrustResult(w, s.backend.SetAutoAccept(r.PathValue("fingerprint"), *req.AutoAccept))
}

func (s *Server) handleRemoveTrusted(w http.ResponseWriter, r *http.Request) {
	s.writeTrustResult(w, s.backend.RemoveTrusted(r.PathValue("fingerprint")))
}

func (s *Server) writeTrustResult(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, secure.ErrNotTrusted):
		writeAPIError(w, http.StatusNotFound, "NOT_PAIRED", err.Error())
	case err != nil:
		s.logger.Error("save paired devices", "err", err)
		writeAPIError(w, http.StatusInternalServerError, "SETTINGS_ERROR", "could not save paired devices")
	default:
		w.WriteHeader(http.StatusNoContent)
	}
}

func readSmallJSON(w http.ResponseWriter, r *http.Request, into any) bool {
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10))
	dec.DisallowUnknownFields()
	if err := dec.Decode(into); err != nil {
		writeAPIError(w, http.StatusBadRequest, "BAD_REQUEST", "invalid json body: "+err.Error())
		return false
	}
	return true
}
