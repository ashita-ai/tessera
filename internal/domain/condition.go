package domain

import (
	"crypto/ed25519"
	"encoding/base64"
)

// ReleaseCondition is an explicit request by the consumer to review future
// changes even when normal compatibility checks would permit publication.
// Its ID changes whenever a team replaces or re-enables the condition.
type ReleaseCondition struct {
	ID              string         `json:"id"`
	Trigger         ReleaseTrigger `json:"trigger"`
	VerificationKey string         `json:"verification_key,omitempty"`
}

type ReleaseTrigger string

const (
	ReviewOperation ReleaseTrigger = "operation_change"
	ReviewInterface ReleaseTrigger = "interface_change"
	// Distinct trigger values are intentional. Older servers must reject
	// these rules instead of silently accepting an unsigned approval.
	SignedOperation ReleaseTrigger = "signed_operation_change"
	SignedInterface ReleaseTrigger = "signed_interface_change"
)

func (t ReleaseTrigger) Valid() bool {
	return t == ReviewOperation || t == ReviewInterface || t.Signed()
}
func (t ReleaseTrigger) Signed() bool        { return t == SignedOperation || t == SignedInterface }
func (t ReleaseTrigger) InterfaceWide() bool { return t == ReviewInterface || t == SignedInterface }

func (rule ReleaseCondition) Valid() bool {
	if !rule.Trigger.Valid() || rule.ID == "" {
		return false
	}
	if !rule.Trigger.Signed() {
		return rule.VerificationKey == ""
	}
	return VerificationKey(rule.VerificationKey) != nil
}

// VerificationKey accepts one canonical base64 representation of the public key.
func VerificationKey(encoded string) ed25519.PublicKey {
	if len(encoded) != base64.StdEncoding.EncodedLen(ed25519.PublicKeySize) {
		return nil
	}
	raw, err := base64.StdEncoding.Strict().DecodeString(encoded)
	if err != nil || len(raw) != ed25519.PublicKeySize {
		return nil
	}
	return ed25519.PublicKey(raw)
}

// ReviewRequirement freezes the scope at proposal time. Consumers may hold
// several independent conditions across operations on the same producer.
type ReviewRequirement struct {
	ReleaseCondition
	DependencyID  string   `json:"dependency_id"`
	InterfaceID   string   `json:"interface_id"`
	InterfaceName string   `json:"interface_name"`
	Operation     string   `json:"operation"`
	UsedFields    []string `json:"used_fields,omitempty"`
}
