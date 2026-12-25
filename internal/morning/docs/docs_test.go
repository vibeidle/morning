package docs_test

import (
	"encoding/json/v2"
	"os"
	"reflect"
	"testing"

	"github.com/vibeidle/morning/internal/morning/docs"
)

func TestOpenAPIChangesOnlyDeploymentMetadata(t *testing.T) {
	t.Parallel()
	checkDeploymentMetadata(t, "first_session", "v1.2.3")
}

func TestOpenAPIDeploymentPrerelease(t *testing.T) {
	t.Parallel()
	checkDeploymentMetadata(t, "second_session", "v2.0.0-rc1")
}

func TestOpenAPIDeploymentDevelopment(t *testing.T) {
	t.Parallel()
	checkDeploymentMetadata(t, "morning_session", "(dev)")
}

func TestOpenAPIDeploymentRepeated(t *testing.T) {
	t.Parallel()
	checkDeploymentMetadata(t, "first_session", "v1.2.3")
}

func checkDeploymentMetadata(t *testing.T, cookie, version string) {
	t.Helper()
	original, err := os.ReadFile("openapi.json")
	if err != nil {
		t.Fatal(err)
	}
	var expected map[string]any
	if err := json.Unmarshal(original, &expected); err != nil {
		t.Fatal(err)
	}

	data, err := docs.OpenAPI(cookie, version)
	if err != nil {
		t.Fatal(err)
	}
	var document map[string]any
	if err := json.Unmarshal(data, &document); err != nil {
		t.Fatal(err)
	}
	if got := document["info"].(map[string]any)["version"]; got != version {
		t.Fatalf("version=%v, want %s", got, version)
	}
	schemes := document["components"].(map[string]any)["securitySchemes"].(map[string]any)
	if got := schemes["CookieAuth"].(map[string]any)["name"]; got != cookie {
		t.Fatalf("cookie=%v, want %s", got, cookie)
	}
	expected["info"].(map[string]any)["version"] = version
	expected["components"].(map[string]any)["securitySchemes"].(map[string]any)["CookieAuth"].(map[string]any)["name"] = cookie
	if !reflect.DeepEqual(document, expected) {
		t.Fatal("deployment rendering changed the API contract")
	}
}
