// Package pbconvert holds proto↔domain conversion helpers shared by both
// the httpapi and grpcapi transport packages.
package pbconvert

import (
	pb "github.com/BrandonDHaskell/Portunus/server/api/portunus/v1"
	"github.com/BrandonDHaskell/Portunus/server/internal/portunus/types"
)

// DomainProvisionStatusToProto maps a domain ProvisionStatus to its proto
// representation. Both transports call this to avoid duplicating the switch.
func DomainProvisionStatusToProto(s types.ProvisionStatus) pb.ProvisionStatus {
	switch s {
	case types.ProvisionStatusPendingCreated:
		return pb.ProvisionStatus_PROVISION_STATUS_PENDING_CREATED
	case types.ProvisionStatusDuplicateActive:
		return pb.ProvisionStatus_PROVISION_STATUS_DUPLICATE_ACTIVE
	case types.ProvisionStatusDuplicateInactive:
		return pb.ProvisionStatus_PROVISION_STATUS_DUPLICATE_INACTIVE
	case types.ProvisionStatusDuplicatePending:
		return pb.ProvisionStatus_PROVISION_STATUS_DUPLICATE_PENDING
	case types.ProvisionStatusUnauthorized:
		return pb.ProvisionStatus_PROVISION_STATUS_UNAUTHORIZED
	case types.ProvisionStatusEnrolled:
		return pb.ProvisionStatus_PROVISION_STATUS_ENROLLED
	case types.ProvisionStatusReactivated:
		return pb.ProvisionStatus_PROVISION_STATUS_REACTIVATED
	case types.ProvisionStatusSponsorNotActive:
		return pb.ProvisionStatus_PROVISION_STATUS_SPONSOR_NOT_ACTIVE
	case types.ProvisionStatusNotReactivatable:
		return pb.ProvisionStatus_PROVISION_STATUS_NOT_REACTIVATABLE
	case types.ProvisionStatusDoorsChanged:
		return pb.ProvisionStatus_PROVISION_STATUS_DOORS_CHANGED
	default:
		return pb.ProvisionStatus_PROVISION_STATUS_UNSPECIFIED
	}
}

// ProvisionRequestFromProto maps a ProvisionCredentialRequest to its domain
// form. Both transports call it, so a new field cannot reach one and not the
// other.
func ProvisionRequestFromProto(p *pb.ProvisionCredentialRequest) types.ProvisionCredentialRequest {
	return types.ProvisionCredentialRequest{
		ModuleID:      p.GetModuleId(),
		CredentialUID: p.GetCredentialUid(),
		SponsorUID:    p.GetSponsorCredentialUid(),
		Nonce:         p.GetNonce(),
		RequestedAt:   p.GetRequestedAt(),
		DoorMask:      p.GetDoorMask(),
		DoorsDigest:   p.GetDoorsDigest(),
	}
}

// SponsorDoorsRequestFromProto maps a SponsorDoorsRequest for both transports.
func SponsorDoorsRequestFromProto(p *pb.SponsorDoorsRequest) types.SponsorDoorsRequest {
	return types.SponsorDoorsRequest{
		ModuleID:    p.GetModuleId(),
		SponsorUID:  p.GetSponsorCredentialUid(),
		Nonce:       p.GetNonce(),
		RequestedAt: p.GetRequestedAt(),
	}
}

// SponsorDoorsResponseToProto maps the reply for both transports.
func SponsorDoorsResponseToProto(r types.SponsorDoorsResponse) *pb.SponsorDoorsResponse {
	out := &pb.SponsorDoorsResponse{
		Known:       r.Known,
		DoorsDigest: r.DoorsDigest,
		Truncated:   r.Truncated,
		Detail:      r.Detail,
	}
	switch r.Status {
	case types.SponsorDoorsOK:
		out.Status = pb.SponsorDoorsStatus_SPONSOR_DOORS_STATUS_OK
	case types.SponsorDoorsUnauthorized:
		out.Status = pb.SponsorDoorsStatus_SPONSOR_DOORS_STATUS_UNAUTHORIZED
	case types.SponsorDoorsSponsorNotActive:
		out.Status = pb.SponsorDoorsStatus_SPONSOR_DOORS_STATUS_SPONSOR_NOT_ACTIVE
	}
	for _, n := range r.DoorNames {
		out.Doors = append(out.Doors, &pb.SponsorDoor{Name: n})
	}
	return out
}
