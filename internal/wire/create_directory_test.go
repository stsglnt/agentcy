package wire

import (
	"strings"
	"testing"
)

// createWithDirectory returns a create request whose directory field is the raw JSON
// value directory, or a request without the field when directory is empty.
func createWithDirectory(directory string) string {
	request := `{"workspace":"` + testIsolatedWorkspace + `","action":"create","brief":"Work","initiator":"Lead","invitees":["W"]`
	if directory != "" {
		request += `,"directory":` + directory
	}
	return request + "}"
}

func TestCreateDirectoryIsOptionalAndOmittedWhenNull(t *testing.T) {
	for _, raw := range []string{createWithDirectory(""), createWithDirectory("null")} {
		request, err := DecodeRequest([]byte(raw))
		if err != nil {
			t.Fatalf("decode %s: %v", raw, err)
		}
		create := request.(*Create)
		if create.Directory != nil {
			t.Errorf("%s: Directory = %q, want nil", raw, *create.Directory)
		}
		if encoded := Encode(create).Compact(); strings.Contains(encoded, `"directory"`) {
			t.Errorf("%s: encoding %s carries directory", raw, encoded)
		}
	}
}

func TestCreateDirectoryRoundTrips(t *testing.T) {
	request, err := DecodeRequest([]byte(createWithDirectory(`"/work/repo"`)))
	if err != nil {
		t.Fatal(err)
	}
	create := request.(*Create)
	if create.Directory == nil || *create.Directory != "/work/repo" {
		t.Fatalf("Directory = %v, want /work/repo", create.Directory)
	}
	encoded := Encode(create).Compact()
	if !strings.HasSuffix(encoded, `,"directory":"/work/repo"}`) {
		t.Errorf("encoding %s does not end with the directory", encoded)
	}
	if _, err := DecodeRequest([]byte(encoded)); err != nil {
		t.Errorf("round trip: %v", err)
	}
}

func TestCreateDirectoryMustBeAnAbsolutePath(t *testing.T) {
	for _, directory := range []string{`""`, `"relative/repo"`, `"/work/\u0000repo"`, `"/` + strings.Repeat("a", MaxDirectoryLength) + `"`, `7`} {
		if _, err := DecodeRequest([]byte(createWithDirectory(directory))); err == nil {
			t.Errorf("directory %.40s was accepted", directory)
		}
	}
}
