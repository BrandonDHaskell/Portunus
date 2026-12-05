package types

// ProvisionCredentialRequest is the domain type for device-initiated provisioning.
// CredentialUID carries the raw RFID UID bytes of the new credential's card.
// Only the capture path is supported: PEU scan → pending_authorization record;
// an admin approves it via the console.
type ProvisionCredentialRequest struct {
	ModuleID      string `json:"module_id"`
	CredentialUID []byte `json:"credential_uid"` // raw UID of the credential's card (1–10 bytes)
	// SponsorUID is the raw UID of the sponsor's card (1-10 bytes): an active
	// credential who scanned first and confirmed. Required.
	SponsorUID []byte `json:"sponsor_credential_uid"`
	// Nonce and RequestedAt are replay protection, checked by the transport
	// before the service sees the request (as on AccessRequest).
	Nonce       []byte `json:"nonce,omitempty"`
	RequestedAt string `json:"requested_at,omitempty"`
	// DoorMask and DoorsDigest are the sponsor's choice on a PEU door picker:
	// bit i picks row i of the SponsorDoorsResponse whose digest this is.
	// Empty DoorsDigest copies every door the sponsor holds.
	DoorMask    uint32 `json:"door_mask,omitempty"`
	DoorsDigest []byte `json:"doors_digest,omitempty"`
}

// ProvisionStatus represents the outcome of a device-initiated provisioning request.
type ProvisionStatus string

const (
	ProvisionStatusPendingCreated    ProvisionStatus = "pending_created"
	ProvisionStatusDuplicateActive   ProvisionStatus = "duplicate_active"
	ProvisionStatusDuplicateInactive ProvisionStatus = "duplicate_inactive"
	ProvisionStatusDuplicatePending  ProvisionStatus = "duplicate_pending"
	ProvisionStatusUnauthorized      ProvisionStatus = "unauthorized"
	ProvisionStatusEnrolled          ProvisionStatus = "enrolled"
	ProvisionStatusReactivated       ProvisionStatus = "reactivated"
	ProvisionStatusSponsorNotActive  ProvisionStatus = "sponsor_not_active"
	ProvisionStatusNotReactivatable  ProvisionStatus = "not_reactivatable"
	ProvisionStatusDoorsChanged      ProvisionStatus = "doors_changed"
)

// SponsorDoorsRequest asks for the doors a sponsor can hand on, for a PEU's
// door picker.
type SponsorDoorsRequest struct {
	ModuleID    string `json:"module_id"`
	SponsorUID  []byte `json:"sponsor_credential_uid"`
	Nonce       []byte `json:"nonce,omitempty"`
	RequestedAt string `json:"requested_at,omitempty"`
}

// SponsorDoorsStatus is the outcome of a SponsorDoorsRequest.
type SponsorDoorsStatus string

const (
	SponsorDoorsOK               SponsorDoorsStatus = "ok"
	SponsorDoorsUnauthorized     SponsorDoorsStatus = "unauthorized"
	SponsorDoorsSponsorNotActive SponsorDoorsStatus = "sponsor_not_active"
)

// SponsorDoorsResponse lists the sponsor's doors by name, in the order a
// pick's mask refers to.
type SponsorDoorsResponse struct {
	Known       bool               `json:"known"`
	Status      SponsorDoorsStatus `json:"status"`
	DoorNames   []string           `json:"door_names"`
	DoorsDigest []byte             `json:"doors_digest,omitempty"`
	Truncated   bool               `json:"truncated,omitempty"`
	Detail      string             `json:"detail,omitempty"`
}

// ProvisionCredentialResponse is the domain response for device-initiated provisioning.
type ProvisionCredentialResponse struct {
	OK           bool            `json:"ok"`
	Known        bool            `json:"known"`
	CredentialID string          `json:"credential_id,omitempty"`
	Status       ProvisionStatus `json:"status,omitempty"`
	Detail       string          `json:"detail,omitempty"`
}
