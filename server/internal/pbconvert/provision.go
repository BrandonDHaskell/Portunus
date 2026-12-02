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
	}
}
