package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/BrandonDHaskell/Portunus/server/internal/portunus/store"
	"github.com/BrandonDHaskell/Portunus/server/internal/portunus/types"
)

const (
	defaultAuditLogLimit = 50
	maxAuditLogLimit     = 200
)

// AuditLogService reads the audit log for the audit log viewer and the
// History panels. It only reads; there is no way to edit or delete entries.
type AuditLogService struct {
	audit   store.AuditReader
	admins  store.AdminUserStore
	modules store.ModuleAdminStore
	members store.MemberLabelReader
}

// NewAuditLogService returns an AuditLogService; every store is required.
func NewAuditLogService(audit store.AuditReader, admins store.AdminUserStore, modules store.ModuleAdminStore, members store.MemberLabelReader) (*AuditLogService, error) {
	if audit == nil || admins == nil || modules == nil || members == nil {
		return nil, errors.New("audit log service: audit, admin user, module and member stores are required")
	}
	return &AuditLogService{audit: audit, admins: admins, modules: modules, members: members}, nil
}

// List returns one page of entries matching q, newest first.
func (s *AuditLogService) List(ctx context.Context, q types.AuditLogQuery) (types.AuditLogPage, error) {
	limit := q.Limit
	switch {
	case limit <= 0:
		limit = defaultAuditLogLimit
	case limit > maxAuditLogLimit:
		limit = maxAuditLogLimit
	}
	f := store.AuditFilter{
		ActorUUID: q.ActorUUID, Action: q.Action, ResourceID: q.ResourceID,
		Result: q.Result, Since: q.Since, Until: q.Until, Limit: limit + 1,
	}
	switch q.ResourceType {
	case "":
	case store.AuditSubjectMember:
		f.ResourceTypes = []string{"member", "member_access"}
	default:
		f.ResourceTypes = []string{q.ResourceType}
	}
	if q.SubjectKind != "" {
		f.Subject = &store.AuditSubject{Kind: q.SubjectKind, ID: q.SubjectID}
	}
	if q.Before != nil {
		f.Before = &store.AuditCursor{OccurredAtMS: q.Before.OccurredAtMS, ID: q.Before.ID}
	}

	recs, err := s.audit.ListAudit(ctx, f)
	if err != nil {
		return types.AuditLogPage{}, fmt.Errorf("list audit entries: %w", err)
	}
	var page types.AuditLogPage
	if len(recs) > limit {
		recs = recs[:limit]
		last := recs[limit-1]
		page.Next = &types.AuditCursor{OccurredAtMS: last.OccurredAt.UnixMilli(), ID: last.ID}
	}
	if len(recs) == 0 {
		return page, nil
	}

	names, err := s.names(ctx, recs)
	if err != nil {
		return types.AuditLogPage{}, err
	}
	page.Entries = make([]types.AuditLogEntry, 0, len(recs))
	for _, r := range recs {
		e := types.AuditLogEntry{
			ID: r.ID, OccurredAt: r.OccurredAt,
			ActorUUID: r.ActorUUID, ActorType: string(r.ActorType),
			Action: r.Action, ResourceType: r.ResourceType, ResourceID: r.ResourceID,
			Result: r.Result, Details: r.Details, IP: r.IPAddress,
		}
		if r.ActorType == store.ActorTypeAdmin {
			e.ActorUsername = names.admins[r.ActorUUID]
		}
		e.ResourceName = names.resource(r.ResourceType, r.ResourceID)
		if m := detailsMember(r); m != "" {
			e.MemberUUID, e.MemberLabel = m, names.labels[m]
		}
		page.Entries = append(page.Entries, e)
	}
	return page, nil
}

// detailsMember is the member a door grant entry is about, from its details.
func detailsMember(r store.AuditEntry) string {
	if r.ResourceType != "door_authorization" || r.Details == "" {
		return ""
	}
	var d struct {
		MemberUUID string `json:"member_uuid"`
	}
	if json.Unmarshal([]byte(r.Details), &d) != nil {
		return ""
	}
	return d.MemberUUID
}

type auditNames struct {
	admins, doors, modules, labels map[string]string
}

func (n auditNames) resource(typ, id string) string {
	switch typ {
	case "admin_user":
		return n.admins[id]
	case "door", "door_authorization":
		return n.doors[id]
	case "module":
		return n.modules[id]
	case "member", "member_access":
		return n.labels[id]
	}
	return ""
}

// names resolves every name a page needs: a handful of small lists, and the
// labels of the members it mentions in one query.
func (s *AuditLogService) names(ctx context.Context, recs []store.AuditEntry) (auditNames, error) {
	n := auditNames{admins: map[string]string{}, doors: map[string]string{}, modules: map[string]string{}}
	users, err := s.admins.ListAdminUsers(ctx)
	if err != nil {
		return n, fmt.Errorf("list admin users: %w", err)
	}
	for _, u := range users {
		n.admins[u.UUID] = u.Username
	}
	doors, err := s.modules.ListDoors(ctx)
	if err != nil {
		return n, fmt.Errorf("list doors: %w", err)
	}
	for _, d := range doors {
		n.doors[d.DoorID] = d.Name
	}
	mods, err := s.modules.ListModules(ctx)
	if err != nil {
		return n, fmt.Errorf("list modules: %w", err)
	}
	for _, m := range mods {
		n.modules[m.ModuleID] = m.DisplayName
	}
	var members []string
	for _, r := range recs {
		if r.ResourceType == "member" || r.ResourceType == "member_access" {
			members = append(members, r.ResourceID)
		}
		if m := detailsMember(r); m != "" {
			members = append(members, m)
		}
	}
	if n.labels, err = s.members.MemberLabels(ctx, members); err != nil {
		return n, fmt.Errorf("member labels: %w", err)
	}
	return n, nil
}
