package projectcontracts

import (
	"encoding/json"
	"testing"
)

func TestApplicationHostname(t *testing.T) {
	for _, host := range []string{"webdav.apps.operator.invalid", "files-2.apps.operator.invalid"} {
		if !ValidApplicationHostname(host) {
			t.Fatal(host)
		}
	}
	for _, host := range []string{"https://webdav.apps.operator.invalid", "*.apps.operator.invalid", "apps.operator.invalid.", "UPPER.apps.operator.invalid", "-a.apps.operator.invalid", "a..apps.operator.invalid", "x.apps.operator.invalid:8080", "x.apps.operator.invalid\nimport x"} {
		if ValidApplicationHostname(host) {
			t.Fatal(host)
		}
	}
}

func TestApplicationHostnameDeclaration(t *testing.T) {
	d, err := ParseProjectDeclaration(fixtureRead(t, "webdav.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	a := d.Resources["webdav"].Application
	a.ArtifactDescriptor = "deploy/artifact.json"
	a.Endpoint = &ApplicationEndpoint{Exposure: ApplicationPublicHTTPS, Hostname: "webdav.apps.operator.invalid"}
	raw, _ := json.Marshal(d)
	if _, err := ParseProjectDeclaration(raw); err != nil {
		t.Fatal(err)
	}
	a.Endpoint.EndpointRef = "ambiguous.ref"
	raw, _ = json.Marshal(d)
	if _, err := ParseProjectDeclaration(raw); err == nil {
		t.Fatal("two endpoint authorities accepted")
	}
}
