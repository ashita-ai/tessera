package shipping

import (
	"encoding/json"
	"net/http"
)

func Routes() *http.ServeMux {
	mux := http.NewServeMux()
	mux.HandleFunc("POST /labels", label)
	mux.HandleFunc("POST /quotes", quote)
	mux.HandleFunc("GET /zones", zones)
	return mux
}

func label(w http.ResponseWriter, r *http.Request) {
	var order Order
	decoder := json.NewDecoder(r.Body)
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&order); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	send(w, order)
}

func quote(w http.ResponseWriter, r *http.Request) {
	var order Order
	if err := json.NewDecoder(r.Body).Decode(&order); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	send(w, order)
}

func send(w http.ResponseWriter, order Order) {
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]any{
		"id": order.ID, "parcels": order.Parcels, "days": order.days(),
	})
}

func zones(w http.ResponseWriter, _ *http.Request) {
	json.NewEncoder(w).Encode([]string{"domestic"})
}
