package shipping

type Order struct {
	ID      string `json:"id"`
	Parcels int    `json:"parcels"`
}

func (o Order) days() int {
	return 5
}
