package store

import (
	"context"
	"time"
)

// ListCursor is a keyset position in a list's newest-first order: rows
// created strictly before (CreatedAtMS, ID). ID breaks ties.
type ListCursor struct {
	CreatedAtMS int64
	ID          string
}

// Module list states. ModuleStateDefault hides revoked modules, as the list
// always has; ModuleStateAll shows every module.
const (
	ModuleStateDefault      = ""
	ModuleStateAll          = "all"
	ModuleStateDiscovered   = "discovered"
	ModuleStateCommissioned = "commissioned" // in service: commissioned, not revoked
	ModuleStateStale        = "stale"        // in service, last heard before StaleBefore
	ModuleStateNeverSeen    = "never_seen"   // in service, never heard from
	ModuleStateRevoked      = "revoked"
)

// Door list states. DoorStateDefault hides retired doors.
const (
	DoorStateDefault = ""
	DoorStateAll     = "all"
	DoorStateRetired = "retired"
)

// MemberListFilter selects a page of members, newest first.
type MemberListFilter struct {
	Search       string // in the label, or a UUID prefix; case-insensitive
	Status       MemberStatus
	Provisioning ProvisioningStatus
	Before       *ListCursor
	Limit        int // 0 or less means 50
}

// ModuleListFilter selects a page of modules, newest first.
type ModuleListFilter struct {
	Search      string // in the module ID, display name or location
	Type        ModuleType
	State       string    // one of the ModuleState* constants
	StaleBefore time.Time // for ModuleStateStale: last seen before this
	Before      *ListCursor
	Limit       int
}

// DoorListFilter selects a page of doors, newest first.
type DoorListFilter struct {
	Search string // in the door ID, name or location
	State  string // one of the DoorState* constants
	Before *ListCursor
	Limit  int
}

// AdminUserListFilter selects a page of console accounts, newest first.
type AdminUserListFilter struct {
	Search  string // in the username
	RoleID  string
	Enabled *bool
	Before  *ListCursor
	Limit   int
}

// The admin lists read a page at a time. Each method returns up to Limit
// rows; the caller asks for one more than a page to learn whether another
// follows.

// MemberPager pages the member list.
type MemberPager interface {
	ListMembersPage(ctx context.Context, f MemberListFilter) ([]MemberAccessRecord, error)
}

// ModulePager pages the module and door lists.
type ModulePager interface {
	ListModulesPage(ctx context.Context, f ModuleListFilter) ([]ModuleRecord, error)
	ListDoorsPage(ctx context.Context, f DoorListFilter) ([]DoorRecord, error)
}

// AdminUserPager pages the console account list.
type AdminUserPager interface {
	ListAdminUsersPage(ctx context.Context, f AdminUserListFilter) ([]AdminUserRecord, error)
}
