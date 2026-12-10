package v1beta3

import "encoding/json"

type stringOrValueFromJSON StringOrValueFrom

// UnmarshalJSON accepts both the scalar form used by existing preflight specs
// and the v1beta3 object form.
func (s *StringOrValueFrom) UnmarshalJSON(data []byte) error {
	if len(data) > 0 && data[0] == '"' {
		var value string
		if err := json.Unmarshal(data, &value); err != nil {
			return err
		}
		*s = StringOrValueFrom{Value: &value, scalar: true}
		return nil
	}
	var value stringOrValueFromJSON
	if err := json.Unmarshal(data, &value); err != nil {
		return err
	}
	*s = StringOrValueFrom(value)
	return nil
}

// MarshalJSON preserves scalar values when re-encoding existing specs.
func (s StringOrValueFrom) MarshalJSON() ([]byte, error) {
	if s.scalar && s.Value != nil && s.ValueFrom == nil {
		return json.Marshal(s.Value)
	}
	return json.Marshal(stringOrValueFromJSON(s))
}
