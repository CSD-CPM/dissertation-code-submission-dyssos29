package domain

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
)

// decodeJSONObject validates that the evidence is
// exactly one JSON object with no trailing JSON data.
func decodeJSONObject(data []byte, target *any) error {
	if !isJSONObject(data) {
		return errors.New("evidence must be a JSON object")
	}

	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.UseNumber()

	if err := decoder.Decode(target); err != nil {
		return err
	}

	var extra any
	if err := decoder.Decode(&extra); !errors.Is(err, io.EOF) {
		return errors.New("trailing JSON data")
	}

	return nil
}

func canonicalJSON(value any) ([]byte, error) {
	return json.Marshal(value)
}
