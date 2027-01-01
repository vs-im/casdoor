package object

import (
	"bytes"
	"compress/flate"
	"encoding/base64"
	"testing"
)

func TestDecodeSamlMessageLimitsInflatedSize(t *testing.T) {
	for size, wantError := range map[int]bool{maxSamlMessageSize: false, maxSamlMessageSize + 1: true, 50 * maxSamlMessageSize: true} {
		var buffer bytes.Buffer
		writer, err := flate.NewWriter(&buffer, flate.BestCompression)
		if err != nil {
			t.Fatal(err)
		}
		if _, err = writer.Write(bytes.Repeat([]byte("a"), size)); err != nil {
			t.Fatal(err)
		}
		if err = writer.Close(); err != nil {
			t.Fatal(err)
		}

		data, err := decodeSamlMessage(base64.StdEncoding.EncodeToString(buffer.Bytes()))
		if (err != nil) != wantError {
			t.Fatalf("size %d: error = %v, want error: %v", size, err, wantError)
		}
		if err == nil && len(data) != size {
			t.Fatalf("size %d: decoded %d bytes", size, len(data))
		}
	}
}
