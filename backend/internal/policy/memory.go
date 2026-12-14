package policy

import (
	"bytes"
	"encoding/json"

	"go.starlark.net/starlark"
)

const maxMemoryBytes = 4096

func memoryContext(values starlark.StringDict, input Input, budget *byteBudget) error {
	asValue := func(data json.RawMessage) (starlark.Value, error) {
		if len(data) == 0 {
			return starlark.None, nil
		}
		if len(data) > maxMemoryBytes {
			return nil, ErrBudget
		}
		if err := budget.spend(len(data)); err != nil {
			return nil, err
		}
		return parseJSON(data)
	}
	for name, data := range map[string]json.RawMessage{
		"memory": input.Memory, "target_memory": input.TargetMemory,
	} {
		value, err := asValue(data)
		if err != nil {
			return err
		}
		values[name] = value
	}
	values["pending_memory"] = starlark.None
	if input.PendingMemory != nil {
		pending := input.PendingMemory
		value, err := asValue(pending.Data)
		if err != nil {
			return err
		}
		dict := starlark.NewDict(5)
		for _, entry := range []struct {
			name  string
			value starlark.Value
		}{
			{"data", value},
			{"action", starlark.String(pending.Action)},
			{"scope", starlark.String(pending.Scope)},
			{"evidence", starlark.String(pending.Evidence)},
			{"require_delivery", starlark.Bool(pending.RequireDelivery)},
		} {
			if err := dict.SetKey(starlark.String(entry.name), entry.value); err != nil {
				return err
			}
		}
		values["pending_memory"] = dict
	}
	return nil
}

func readMemoryProposal(value starlark.Value, budget *byteBudget) (*MemoryProposal, error) {
	dict, ok := value.(*starlark.Dict)
	if !ok || dict.Len() < 2 || dict.Len() > 5 {
		return nil, resultError("invalid memory proposal fields")
	}
	proposal := &MemoryProposal{}
	for _, entry := range dict.Items() {
		field, _ := starlark.AsString(entry[0])
		switch field {
		case "action":
			proposal.Action, _ = starlark.AsString(entry[1])
		case "scope":
			proposal.Scope, _ = starlark.AsString(entry[1])
		case "evidence":
			proposal.Evidence, _ = starlark.AsString(entry[1])
		case "require_delivery":
			require, valid := entry[1].(starlark.Bool)
			if !valid {
				return nil, resultError("require_delivery must be a boolean")
			}
			proposal.RequireDelivery = bool(require)
		case "data":
			var data bytes.Buffer
			limited := byteBudget{
				remaining:  min(budget.remaining, maxMemoryBytes),
				unitCapped: budget.unitCapped && budget.remaining <= maxMemoryBytes,
			}
			if err := encodeJSON(&data, entry[1], &limited, 0); err != nil {
				return nil, err
			}
			if err := budget.spend(data.Len()); err != nil {
				return nil, err
			}
			proposal.Data = data.Bytes()
		default:
			return nil, resultError("unknown memory proposal field")
		}
	}
	if proposal.Scope != "independent" && proposal.Scope != "target" {
		return nil, resultError("memory scope must be independent or target")
	}
	switch proposal.Action {
	case "write":
		if len(proposal.Data) == 0 || (proposal.Evidence != "original" && proposal.Evidence != "written") {
			return nil, resultError("memory write requires data and an evidence choice")
		}
	case "forget":
		if len(proposal.Data) != 0 || proposal.Evidence != "" || proposal.RequireDelivery {
			return nil, resultError("forget only accepts scope")
		}
	default:
		return nil, resultError("invalid memory action")
	}
	return proposal, nil
}
