package shipping

type Order struct {
	ID      string `json:"id"`
	Parcels int    `json:"parcels"`
	Express bool   `json:"express,omitempty"`
}

func (o Order) days() int {
	if o.Express {
		return 1
	}
	return 5
}
