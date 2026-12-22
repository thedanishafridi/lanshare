package web

import (
	"errors"
	"net/http"

	"lanshare/internal/phone"
	"lanshare/internal/protocol"
)

func (s *Server) handleInvitePhone(w http.ResponseWriter, _ *http.Request) {
	st, err := s.backend.InvitePhone()
	switch {
	case errors.Is(err, phone.ErrGhost):
		writeAPIError(w, http.StatusConflict, "GHOST_MODE", err.Error())
	case errors.Is(err, phone.ErrNoNetwork):
		writeAPIError(w, http.StatusServiceUnavailable, "NO_NETWORK", err.Error())
	case err != nil:
		s.logger.Warn("phone invite failed", "err", err)
		writeAPIError(w, http.StatusInternalServerError, "INVITE_FAILED", err.Error())
	default:
		writeJSON(w, http.StatusCreated, st)
	}
}

func (s *Server) handleEndInvite(w http.ResponseWriter, _ *http.Request) {
	s.backend.EndPhoneInvite()
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) handleAnswerPhone(w http.ResponseWriter, r *http.Request) {
	var req protocol.PhoneAnswerRequest
	if !readSmallJSON(w, r, &req) {
		return
	}
	s.writePhoneResult(w, s.backend.AnswerPhone(r.PathValue("id"), req.Allow))
}

func (s *Server) handleDisconnectPhone(w http.ResponseWriter, r *http.Request) {
	s.writePhoneResult(w, s.backend.DisconnectPhone(r.PathValue("id")))
}

func (s *Server) writePhoneResult(w http.ResponseWriter, err error) {
	if err != nil {
		writeAPIError(w, http.StatusNotFound, "PHONE_NOT_FOUND", err.Error())
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
