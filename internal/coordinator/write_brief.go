package coordinator

import "github.com/ashita-ai/tessera/internal/domain"

// PublicationBrief is an allow-list of write results. The same JSON field
// names allow a new CLI to project a complete response from an older server.
type PublicationBrief struct {
	Action    string        `json:"action"`
	Receipt   *ReceiptRef   `json:"receipt,omitempty"`
	ChangeSet *ReviewRef    `json:"changeset,omitempty"`
	Contracts []ContractRef `json:"contracts,omitempty"`
}

type ResponseBrief struct {
	ConsumerServiceID  string             `json:"consumer_service_id,omitempty"`
	Response           domain.AckResponse `json:"response,omitempty"`
	AcknowledgmentID   string             `json:"acknowledgment_id,omitempty"`
	ChangeSet          *ReviewRef         `json:"changeset"`
	PublishedContracts []ContractRef      `json:"published_contracts,omitempty"`
	PublicationReceipt *ReceiptRef        `json:"publication_receipt,omitempty"`
}

type ReviewRef struct {
	ID      string                 `json:"id"`
	Service string                 `json:"service_id"`
	Status  domain.ChangeSetStatus `json:"status"`
	Commit  string                 `json:"commit_sha,omitempty"`
	Forced  bool                   `json:"force_published,omitempty"`
}

type ContractRef struct {
	ID        string          `json:"id"`
	Interface string          `json:"interface_id"`
	Service   string          `json:"service_id"`
	Version   string          `json:"version"`
	Protocol  domain.Protocol `json:"protocol"`
	Commit    string          `json:"commit_sha,omitempty"`
}

func reviewRef(cs *domain.ChangeSet) *ReviewRef {
	if cs == nil {
		return nil
	}
	return &ReviewRef{ID: cs.ID, Service: cs.ServiceID, Status: cs.Status, Commit: cs.CommitSHA, Forced: cs.ForcePublished}
}

func contractRefs(contracts []domain.Contract) []ContractRef {
	refs := make([]ContractRef, len(contracts))
	for i, c := range contracts {
		refs[i] = ContractRef{ID: c.ID, Interface: c.InterfaceID, Service: c.ServiceID, Version: c.Version, Protocol: c.Protocol, Commit: c.CommitSHA}
	}
	return refs
}

func (r PublishResult) Brief() PublicationBrief {
	return PublicationBrief{Action: r.Action, Receipt: r.Receipt, ChangeSet: reviewRef(r.ChangeSet), Contracts: contractRefs(r.Contracts)}
}

func (r ResponseResult) Brief() ResponseBrief {
	return ResponseBrief{ConsumerServiceID: r.ConsumerServiceID, Response: r.Response, AcknowledgmentID: r.AcknowledgmentID, ChangeSet: reviewRef(r.ChangeSet), PublishedContracts: contractRefs(r.PublishedContracts), PublicationReceipt: r.PublicationReceipt}
}
