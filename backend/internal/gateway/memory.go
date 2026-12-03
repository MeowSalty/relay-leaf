package gateway

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"strconv"
	"time"

	"relay-leaf/backend/internal/policy"
	"relay-leaf/backend/internal/recovery"
	"relay-leaf/backend/internal/sessionkey"
)

type policyAttachment struct {
	enabled bool
	owner   recovery.Attachment
	content string
	stage   recovery.Stage
}

func attachment(kind string, owner int64, policyID, content string, enabled bool) policyAttachment {
	id, _ := strconv.ParseInt(policyID, 10, 64)
	return policyAttachment{owner: recovery.Attachment{OwnerKind: kind, OwnerID: owner, PolicyID: id}, content: content, enabled: enabled}
}

func collectMemoryAttachments(profiles map[int64]*plan) map[recovery.Attachment]string {
	active := make(map[recovery.Attachment]string)
	for _, profile := range profiles {
		if profile.entryMemory.enabled && profile.entryMemory.content != "" {
			active[profile.entryMemory.owner] = profile.entryMemory.content
		}
		for _, target := range profile.targets {
			for _, memory := range target.policyMemory {
				if memory.enabled {
					active[memory.owner] = memory.content
				}
			}
		}
	}
	return active
}

func (p *plan) needsMemorySession() bool {
	if p.entryMemory.enabled {
		return true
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
	for _, slot := range m.slots {
		if slot.pending == nil || (!slot.confirmed && slot.pending.Action != "forget") {
			continue
		}
		p := slot.pending
		m.store.Adopt(recovery.Proposal{Snapshot: slot.pendingBaseline, Attempt: attempt, Evidence: p.Evidence, Data: p.Data,
			RequireDelivery: p.RequireDelivery, Forget: p.Action == "forget"},
			recovery.Evidence{Attempt: attempt, Written: written, OriginalMatched: slot.confirmed, DeliveryComplete: delivered}, time.Now())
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

func (m *policyMemory) verifyFinal(final recovery.Scope) bool {
	if m == nil {
		return true
	}
	for _, slot := range m.slots {
		if slot.usedTarget && !slot.targeted.Compatible(final) {
			return false
		}
	}
	for index := range m.slots {
		slot := &m.slots[index]
		if slot.pending != nil && slot.pending.Scope == "target" && !slot.pendingBaseline.Compatible(final) {
			slot.pending = nil
		}
	}
	m.scope = final
	return true
}
