package types

// ── Member provisioning types ────────────────────────────────────────────────

type ProvisionMemberRequest struct {
	ExpiresAt           string `json:"expires_at,omitempty"`            // RFC 3339; omit for no hard deadline
	InactivityLimitDays *int   `json:"inactivity_limit_days,omitempty"` // nil = no inactivity policy
}

// ApprovePendingRequest promotes a pending_authorization member to active.
type ApprovePendingRequest struct {
	ExpiresAt           string `json:"expires_at,omitempty"`  // RFC 3339; omit for no hard deadline
	InactivityLimitDays *int   `json:"inactivity_limit_days"` // required
}

type AttachCredentialRequest struct {
	// CredentialID is the colon-separated hex UID (e.g. "04:A3:2B:1C"). The
	// server hashes it; callers never supply a hash (hazard #1).
	CredentialID string `json:"credential_id"`
}

// MemberInfo is the JSON representation of a member_access row.
type MemberInfo struct {
	UUID                string `json:"uuid"`
	Label               string `json:"label,omitempty"`           // operator's optional name for the member
	CredentialHash      string `json:"credential_hash,omitempty"` // hex prefix — full hash not exposed
	Status              string `json:"status"`
	Enabled             bool   `json:"enabled"`
	ExpiresAt           string `json:"expires_at,omitempty"`
	InactivityLimitDays *int   `json:"inactivity_limit_days,omitempty"`
	ActivatedAt         string `json:"activated_at,omitempty"`
	LastAccessAt        string `json:"last_access_at,omitempty"`
	ProvisioningStatus  string `json:"provisioning_status"`
	CreatedAt           string `json:"created_at"`
	CreatedByUUID       string `json:"created_by_uuid,omitempty"`
	ArchivedAt          string `json:"archived_at,omitempty"`
	ArchivedByUUID      string `json:"archived_by_uuid,omitempty"`
}

type ListMembersResponse struct {
	OK      bool         `json:"ok"`
	Members []MemberInfo `json:"members"`
}

type ListPendingAuthorizationsResponse struct {
	OK      bool         `json:"ok"`
	Members []MemberInfo `json:"members"`
}

// ── Door authorization types ─────────────────────────────────────────────────

// GrantAuthorizationRequest grants a member access to a door. The door comes
// from the route. There is no time restriction: none is enforced, so the
// REST decoder rejects one instead of granting at all hours.
type GrantAuthorizationRequest struct {
	MemberUUID string `json:"member_uuid"`
	ExpiresAt  string `json:"expires_at,omitempty"` // RFC 3339; omit for no expiry
}

type DoorAuthorizationInfo struct {
	AuthorizationID int64  `json:"authorization_id"`
	MemberUUID      string `json:"member_uuid"`
	DoorID          string `json:"door_id"`
	GrantedAt       string `json:"granted_at"`
	GrantedByUUID   string `json:"granted_by_uuid,omitempty"`
	ExpiresAt       string `json:"expires_at,omitempty"`
	RevokedAt       string `json:"revoked_at,omitempty"`
	RevokedByUUID   string `json:"revoked_by_uuid,omitempty"`
}

type ListDoorAuthorizationsResponse struct {
	OK             bool                    `json:"ok"`
	Authorizations []DoorAuthorizationInfo `json:"authorizations"`
}
