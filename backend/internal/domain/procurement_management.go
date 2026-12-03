package domain

import (
	"encoding/json"
	"errors"
)

// ProcurementManagement authorizes review of existing memberships only. It is
// not the procurement price policy, an eligibility verdict or an auto executor.
// SQL NULL denotes the original manual product, revision zero.
type ProcurementManagement struct {
	Version  int             `json:"version"`
	Revision int64           `json:"revision"`
	Mode     string          `json:"mode"`
	Scopes   json.RawMessage `json:"scopes,omitempty"`
}

func (m ProcurementManagement) validateAuthorityHeader() error {
	if (m.Version != 1 && m.Version != 2) || m.Revision < 1 || m.Revision > MaxProcurementPolicyRevision ||
		m.Version == 1 && (m.Mode != "manual" && m.Mode != "review" || len(m.Scopes) != 0) || m.Version == 2 && m.Mode != "review" {
		return errors.New("invalid procurement management authority")
	}
	return nil
}

func (m ProcurementManagement) Validate() error {
	if err := m.validateAuthorityHeader(); err != nil {
		return err
	}
	if m.Version == 2 {
		var scopes []json.RawMessage
		if json.Unmarshal(m.Scopes, &scopes) != nil || len(scopes) < 1 || len(scopes) > 100 {
			return errors.New("invalid management scope envelope")
		}
	}
	return nil
}

// DecodeProcurementManagementAuthority reads only a supported authority header.
// It does not validate or authorize scope content. Recovery readers may expose
// its revision for an explicit return to manual, never for eligibility.
func DecodeProcurementManagementAuthority(raw []byte) (ProcurementManagement, error) {
	if _, err := procurementJSONFields(raw, []string{"version", "revision", "mode"}, "scopes"); err != nil {
		return ProcurementManagement{}, err
	}
	type contract ProcurementManagement
	var next contract
	if err := json.Unmarshal(raw, &next); err != nil {
		return ProcurementManagement{}, err
	}
	value := ProcurementManagement(next)
	if err := value.validateAuthorityHeader(); err != nil {
		return ProcurementManagement{}, err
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
