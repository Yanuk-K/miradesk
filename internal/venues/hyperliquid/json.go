package hyperliquid

import "encoding/json"

// jsonAny defers decoding of heterogeneous tuple elements.
type jsonAny struct{ raw json.RawMessage }

func (j *jsonAny) UnmarshalJSON(b []byte) error {
	j.raw = append(json.RawMessage(nil), b...)
	return nil
}

func (j jsonAny) decode(out any) error { return json.Unmarshal(j.raw, out) }
