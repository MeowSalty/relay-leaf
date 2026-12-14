package gateway

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"log/slog"
	"strconv"
	"time"

	"relay-leaf/backend/internal/policy"
	"relay-leaf/backend/internal/recovery"
	"relay-leaf/backend/internal/sessionkey"
)

type policyAttachment struct {
	enabled  bool
	owner    recovery.Attachment
	content  string
	stage    recovery.Stage
	position int
}

func attachment(kind string, owner int64, policyID, content string, enabled bool, position int) policyAttachment {
	id, _ := strconv.ParseInt(policyID, 10, 64)
	return policyAttachment{
		owner:    recovery.Attachment{OwnerKind: kind, OwnerID: owner, PolicyID: id},
		content:  content,
		enabled:  enabled,
		position: position,
	}
}

func collectMemoryAttachments(profiles map[int64]*plan) map[recovery.Attachment]string {
	active := make(map[recovery.Attachment]string)
	for _, profile := range profiles {
		for _, memory := range profile.entryMemory {
			if memory.enabled && memory.content != "" {
				active[memory.owner] = memory.content
			}
		}
		for _, target := range profile.targets {
			for _, memory := range target.policyMemory {
				if memory.enabled && memory.content != "" {
					active[memory.owner] = memory.content
				}
			}
		}
	}
	return active
}

func (p *plan) needsMemorySession() bool {
	for _, attachment := range p.entryMemory {
		if attachment.enabled {
			return true
		}
	}
	for _, target := range p.targets {
		for _, attachment := range target.policyMemory {
			if attachment.enabled {
				return true
			}
		}
	}
	return false
}

type policyMemory struct {
	logger      *slog.Logger
	store       *recovery.Store
	attachments []policyAttachment
	scope       recovery.Scope
	slots       []memorySlot
	finalBody   []byte
}

type memorySlot struct {
	independent, targeted recovery.Snapshot
	pending               *policy.MemoryProposal
	pendingBaseline       recovery.Snapshot
	confirmed             bool
	usedTarget            bool
}

func requestMemoryScope(session sessionkey.Fact, caller int64, op operation) recovery.Scope {
	if session.State != sessionkey.Available {
		return recovery.Scope{}
	}
	digest := sha256.Sum256([]byte(session.Value))
	return recovery.Scope{CallerID: caller, Source: session.Namespace, Session: hex.EncodeToString(digest[:]),
		Operation: string(op.native) + "/" + string(op.endpoint.Operation)}
}

func (m *policyMemory) input(index int, input *policy.Input) *memorySlot {
	if m == nil || index >= len(m.attachments) || !m.attachments[index].enabled {
		return nil
	}
	input.MemoryEnabled = true
	if m.scope.CallerID == 0 {
		return nil
	}
	slot := &m.slots[index]
	base := m.scope
	base.Target = nil
	slot.independent = m.store.Read(m.attachments[index].stage, base, time.Now())
	if m.scope.Target != nil {
		slot.targeted = m.store.Read(m.attachments[index].stage, m.scope, time.Now())
	}
	input.Memory = slot.independent.Data
	input.TargetMemory = slot.targeted.Data
	input.PendingMemory = slot.pending
	return slot
}

func (slot *memorySlot) propose(proposal *policy.MemoryProposal, confirmed bool) {
	if proposal == nil {
		return
	}
	slot.pending = proposal
	slot.confirmed = confirmed
	slot.pendingBaseline = slot.independent
	if proposal.Scope == "target" {
		slot.pendingBaseline = slot.targeted
	}
}

func (m *policyMemory) adopt(attempt string, written, delivered bool) {
	if m == nil {
		return
	}
	for i, slot := range m.slots {
		if slot.pending == nil || (!slot.confirmed && slot.pending.Action != "forget") {
			continue
		}
		p := slot.pending
		adopted := m.store.Adopt(recovery.Proposal{Snapshot: slot.pendingBaseline, Attempt: attempt, Evidence: p.Evidence, Data: p.Data,
			RequireDelivery: p.RequireDelivery, Forget: p.Action == "forget"},
			recovery.Evidence{Attempt: attempt, Written: written, OriginalMatched: slot.confirmed, DeliveryComplete: delivered}, time.Now())
		if m.logger != nil && m.logger.Enabled(context.Background(), slog.LevelDebug) {
			var ownerKind string
			var ownerID, policyID int64
			if i < len(m.attachments) {
				att := m.attachments[i].owner
				ownerKind, ownerID, policyID = att.OwnerKind, att.OwnerID, att.PolicyID
			}
			event := "recovery.memory.discarded"
			if adopted {
				if p.Action == "forget" {
					event = "recovery.memory.evicted"
				} else {
					event = "recovery.memory.adopted"
				}
			}
			m.logger.Debug(event,
				"owner_kind", ownerKind,
				"owner_id", ownerID,
				"policy_id", policyID,
				"scope", p.Scope,
				"action", p.Action,
			)
		}
	}
}

func (m *policyMemory) responseInput(index int, input *policy.Input) *memorySlot {
	if m == nil || index >= len(m.slots) || !m.attachments[index].enabled {
		return nil
	}
	slot := m.input(index, input)
	if m.finalBody != nil {
		input.FinalBody = func(_ context.Context) ([]byte, error) { return m.finalBody, nil }
	}
	return slot
}

func (m *policyMemory) verifyFinal(final recovery.Scope) (int, bool) {
	if m == nil {
		return -1, true
	}
	for index, slot := range m.slots {
		if slot.usedTarget && !slot.targeted.Compatible(final) {
			return index, false
		}
	}
	for index := range m.slots {
		slot := &m.slots[index]
		if slot.pending != nil && slot.pending.Scope == "target" && !slot.pendingBaseline.Compatible(final) {
			if m.logger != nil && m.logger.Enabled(context.Background(), slog.LevelDebug) {
				var ownerKind string
				var ownerID, policyID int64
				if index < len(m.attachments) {
					att := m.attachments[index].owner
					ownerKind, ownerID, policyID = att.OwnerKind, att.OwnerID, att.PolicyID
				}
				m.logger.Debug("recovery.memory.discarded",
					"owner_kind", ownerKind,
					"owner_id", ownerID,
					"policy_id", policyID,
					"scope", slot.pending.Scope,
					"action", slot.pending.Action,
					"reason", "incompatible_final_scope",
				)
			}
			slot.pending = nil
		}
	}
	m.scope = final
	return -1, true
}
