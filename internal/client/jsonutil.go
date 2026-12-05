package client

import (
	"encoding/json"
	"io"
)

func jsonDecode(r io.Reader, v any) error {
	if err := json.NewDecoder(r).Decode(v); err != nil {
		return &APIError{Code: "bad_response", Msg: "yanıt çözülemedi: " + err.Error()}
	}
	return nil
}
