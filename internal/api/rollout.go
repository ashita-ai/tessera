package api

import (
	"net/http"

	"github.com/ashita-ai/tessera/internal/coordinator"
)

func (s *Server) handleTransition(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	q := r.URL.Query()
	t, err := s.coordinator.DeploymentTransition(r.Context(), r.PathValue("contract"), coordinator.DeploymentBaselines{ContractIDs: q["from_contract_id"], InitialInterfaces: q["initial_interface"]})
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, t)
}

func (s *Server) handleRolloutArchive(w http.ResponseWriter, r *http.Request) {
	a, err := s.coordinator.RolloutAt(r.Context(), r.PathValue("contract"), r.PathValue("event"))
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, a)
}

func (s *Server) handleRollout(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	status, err := s.coordinator.CurrentRollout(r.Context(), r.PathValue("contract"), r.URL.Query()["agreement_id"]...)
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, status)
}

func (s *Server) handleProposeRollout(w http.ResponseWriter, r *http.Request) {
	var in coordinator.RolloutRequest
	if err := decodeJSON(r, &in); err != nil {
		writeErr(w, err)
		return
	}
	status, err := s.coordinator.ProposeRollout(r.Context(), r.PathValue("contract"), in)
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, status)
}

func (s *Server) handleRespondRollout(w http.ResponseWriter, r *http.Request) {
	var in coordinator.RolloutResponse
	if err := decodeJSON(r, &in); err != nil {
		writeErr(w, err)
		return
	}
	status, err := s.coordinator.RespondRollout(r.Context(), r.PathValue("contract"), in)
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, status)
}
