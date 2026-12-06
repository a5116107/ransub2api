package domain

import (
	"encoding/json"
	"errors"
	"time"
)

// ProcurementManagement preserves explicit review ownership and scope authority.
// It is not the price policy, an eligibility verdict or an auto executor.
// SQL NULL denotes the original manual product, revision zero.
type ProcurementManagement struct {
	Version                int                       `json:"version"`
	Revision               int64                     `json:"revision"`
	Mode                   string                    `json:"mode"`
	Scopes                 json.RawMessage           `json:"scopes,omitempty"`
	LastRun                *ProcurementMembershipRun `json:"last_run,omitempty"`
	ApprovedSourceGroupIDs []int64                   `json:"approved_source_group_ids,omitempty"`
}

// A committed maintenance result, never a reusable eligibility decision.
type ProcurementMembershipRun struct {
	State     string    `json:"state"`
	At        time.Time `json:"at"`
	Added     int       `json:"added"`
	Removed   int       `json:"removed"`
	Narrowed  int       `json:"narrowed"`
	Pending   int       `json:"pending"`
	Protected int       `json:"protected"`
}

// Expanded source authority is opt-in. Legacy executors and reports retain
// their original boundary; the larger envelope never grants eligibility.
func ProcurementMembershipLimit(version int) int {
	if version == 5 {
		return 1000
	}
	return 100
}

func (m ProcurementManagement) validateAuthorityHeader() error {
	if (m.Version < 1 || m.Version > 5) || m.Revision < 1 || m.Revision > MaxProcurementPolicyRevision ||
		m.Version == 1 && (m.Mode != "manual" && m.Mode != "review" || len(m.Scopes) != 0) || m.Version == 2 && m.Mode != "review" ||
		m.Version >= 3 && m.Mode != "auto" || m.Version < 3 && m.LastRun != nil {
		return errors.New("invalid procurement management authority")
	}
	return nil
}

func (m ProcurementManagement) Validate() error {
	if err := m.validateAuthorityHeader(); err != nil {
		return err
	}
	if m.Version >= 2 {
		var scopes []json.RawMessage
		if json.Unmarshal(m.Scopes, &scopes) != nil || len(scopes) < 1 || len(scopes) > 100 {
			return errors.New("invalid management scope envelope")
		}
	}
	if m.Version >= 4 {
		if len(m.ApprovedSourceGroupIDs) < 1 || len(m.ApprovedSourceGroupIDs) > 100 {
			return errors.New("invalid automatic source authority")
		}
		var previous int64
		for _, id := range m.ApprovedSourceGroupIDs {
			if id <= previous || id > MaxProcurementPolicyRevision {
				return errors.New("invalid automatic source authority")
			}
			previous = id
		}
	} else if m.ApprovedSourceGroupIDs != nil {
		return errors.New("unexpected automatic source authority")
	}
	if r := m.LastRun; r != nil {
		limit := ProcurementMembershipLimit(m.Version)
		if r.At.IsZero() || r.State != "applied" && r.State != "failed" || r.Added < 0 || r.Removed < 0 || r.Narrowed < 0 || r.Pending < 0 || r.Protected < 0 || r.Added > limit || r.Removed > limit || r.Narrowed > limit || r.Pending > limit || r.Protected > limit || r.Added+r.Removed+r.Narrowed+r.Pending+r.Protected > limit || r.State == "failed" && r.Added+r.Removed+r.Narrowed+r.Pending+r.Protected != 0 {
			return errors.New("invalid procurement membership result")
		}
	}
	return nil
}

// DecodeProcurementManagementAuthority reads only a supported authority header.
// It does not validate or authorize scope content. Recovery readers may expose
// its revision for an explicit return to manual, never for eligibility.
func DecodeProcurementManagementAuthority(raw []byte) (ProcurementManagement, error) {
	fields, err := procurementJSONFields(raw, []string{"version", "revision", "mode"}, "scopes", "last_run", "approved_source_group_ids")
	if err != nil {
		return ProcurementManagement{}, err
	}
	lastRun := fields["last_run"]
	delete(fields, "last_run")
	sourceGroups := fields["approved_source_group_ids"]
	delete(fields, "approved_source_group_ids")
	header, err := json.Marshal(fields)
	if err != nil {
		return ProcurementManagement{}, err
	}
	type contract ProcurementManagement
	var next contract
	if err := json.Unmarshal(header, &next); err != nil {
		return ProcurementManagement{}, err
	}
	value := ProcurementManagement(next)
	if err := value.validateAuthorityHeader(); err != nil {
		return ProcurementManagement{}, err
	}
	if len(sourceGroups) > 0 {
		// Recovery remains available even when dynamic source content is corrupt.
		_ = json.Unmarshal(sourceGroups, &value.ApprovedSourceGroupIDs)
	}
	// A malformed report must not block the original recovery action. Strict
	// readers below still reject it instead of inventing a successful run.
	if len(lastRun) > 0 && string(lastRun) != "null" {
		var report ProcurementMembershipRun
		if _, err := procurementJSONFields(lastRun, []string{"state", "at", "added", "removed", "narrowed", "pending", "protected"}); err == nil && json.Unmarshal(lastRun, &report) == nil {
			value.LastRun = &report
		}
	}
	return value, nil
}

func (m *ProcurementManagement) UnmarshalJSON(raw []byte) error {
	value, err := DecodeProcurementManagementAuthority(raw)
	if err != nil {
		return err
	}
	if err = value.Validate(); err != nil {
		return err
	}
	var fields map[string]json.RawMessage
	if err = json.Unmarshal(raw, &fields); err != nil {
		return err
	}
	if _, present := fields["last_run"]; present && (value.Version < 3 || value.LastRun == nil) {
		return errors.New("invalid procurement membership result")
	}
	if _, present := fields["approved_source_group_ids"]; present && value.Version < 4 {
		return errors.New("unexpected automatic source authority")
	}
	*m = value
	return nil
}

func (m ProcurementManagement) MarshalJSON() ([]byte, error) {
	if err := m.Validate(); err != nil {
		return nil, err
	}
	type contract ProcurementManagement
	return json.Marshal(contract(m))
}
