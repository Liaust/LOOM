package loommcp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"loom.local/loom/internal/agentpack"
	"loom.local/loom/internal/localclient"
	"loom.local/loom/internal/observation"
	"loom.local/loom/internal/response"
)

type fixtureSkillAuthority func(context.Context, agentpack.SkillSessionScope) (agentpack.SkillSessionAuthorization, error)

func (f fixtureSkillAuthority) AuthorizeSkillSessionRead(ctx context.Context, scope agentpack.SkillSessionScope) (agentpack.SkillSessionAuthorization, error) {
	return f(ctx, scope)
}

type fixtureSkillRelease func(context.Context, agentpack.SkillSessionAuthorization, agentpack.SkillPackVersion) (agentpack.ReviewedSkillOffer, error)

func (f fixtureSkillRelease) ReadReviewedSkillOffer(ctx context.Context, auth agentpack.SkillSessionAuthorization, pack agentpack.SkillPackVersion) (agentpack.ReviewedSkillOffer, error) {
	return f(ctx, auth, pack)
}

type fixtureSkillLoader func(context.Context, agentpack.SkillOfferBinding, []agentpack.NativeSkillTarget) (agentpack.NativeSkillSessionReceipt, error)

func (f fixtureSkillLoader) ReadNativeSkillEvidence(ctx context.Context, offer agentpack.SkillOfferBinding, targets []agentpack.NativeSkillTarget) (agentpack.NativeSkillSessionReceipt, error) {
	return f(ctx, offer, targets)
}

func skillFixtureRoot(t *testing.T) string {
	t.Helper()
	root := filepath.Join(t.TempDir(), "pack")
	if err := os.CopyFS(root, os.DirFS("../agentpack/testdata/valid-pack")); err != nil {
		t.Fatal(err)
	}
	return root
}

func skillFixture(t *testing.T, root string) (skillSession, []agentpack.SessionSkillEvidence) {
	t.Helper()
	resolved := agentpack.ResolvedRoot{Path: root, Source: agentpack.RootExplicit}
	inventory, err := agentpack.ReadSkillInventory(resolved, agentpack.SkillInventoryOptions{})
	if err != nil || len(inventory.Skills) == 0 {
		t.Fatalf("read fixture inventory: %v", err)
	}
	pack := agentpack.SkillPackVersion{Name: inventory.PackName, Version: inventory.PackVersion}
	scope := agentpack.SkillSessionScope{
		ActorID: testActor, BoxID: testBox, Runtime: "fixture-runtime", ProfileID: "fixture-profile",
		SessionID: "fixture-session", Audience: "project-agent",
	}
	grant := agentpack.SkillSessionAuthorization{Scope: scope, Revision: "fixture-read-1"}
	offer := agentpack.ReviewedSkillOffer{
		Binding: agentpack.SkillOfferBinding{Authorization: grant, Pack: pack, Revision: "fixture-offer-1"},
	}
	want := make([]agentpack.SessionSkillEvidence, 0, len(inventory.Skills))
	for _, skill := range inventory.Skills {
		review := agentpack.ReviewedSkillRevision(pack, skill)
		offer.Skills = append(offer.Skills, agentpack.ReviewedSkillEntry{Name: skill.Ref.Name, ReviewRevision: review, Offered: true})
		want = append(want, agentpack.SessionSkillEvidence{
			Ref: skill.Ref, PackVersion: pack.Version, Version: skill.Version, ReviewRevision: review, Offered: true,
			Installed: agentpack.SessionSkillNotReported, Loaded: agentpack.SessionSkillNotReported,
		})
	}
	reader := agentpack.SessionSkillReader{
		ReleaseRoot: resolved,
		Authority: fixtureSkillAuthority(func(_ context.Context, requested agentpack.SkillSessionScope) (agentpack.SkillSessionAuthorization, error) {
			if requested != scope {
				t.Error("authority received a different session scope")
			}
			return grant, nil
		}),
		Releases: fixtureSkillRelease(func(_ context.Context, current agentpack.SkillSessionAuthorization, requested agentpack.SkillPackVersion) (agentpack.ReviewedSkillOffer, error) {
			if current != grant || requested != pack {
				t.Error("release owner received a different grant or pack")
			}
			return offer, nil
		}),
	}
	return skillSession{reader: reader, scope: scope}, want
}

func connectSkillFixture(t *testing.T, readBinding func() (binding, error), skills *skillSession) *mcp.ClientSession {
	t.Helper()
	server, err := newServer(t.Context(), localclient.Client{}, readBinding, skills)
	if err != nil {
		t.Fatal(err)
	}
	return connectFixture(t, server)
}

func requireSkillTools(t *testing.T, client *mcp.ClientSession, want ...string) *mcp.ListToolsResult {
	t.Helper()
	list, err := client.ListTools(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, tool := range list.Tools {
		if tool.Annotations == nil || !tool.Annotations.ReadOnlyHint {
			t.Fatal("discovered tool is missing the read-only hint")
		}
		names = append(names, tool.Name)
	}
	if !slices.Equal(names, want) || list.NextCursor != "" {
		t.Fatalf("tools = %v, want %v on one page", names, want)
	}
	return list
}

func callSkill(t *testing.T, client *mcp.ClientSession, args string) *mcp.CallToolResult {
	t.Helper()
	params := &mcp.CallToolParams{Name: skillToolName}
	if args != "" {
		params.Arguments = json.RawMessage(args)
	}
	result, err := client.CallTool(t.Context(), params)
	if err != nil {
		t.Fatal(err)
	}
	return result
}

func requireSkillEvidence(t *testing.T, result *mcp.CallToolResult, want []agentpack.SessionSkillEvidence) {
	t.Helper()
	payload, err := json.Marshal(result.StructuredContent)
	if err != nil || result.IsError || len(result.Content) != 1 {
		t.Fatal("expected a successful typed skill result")
	}
	text, ok := result.Content[0].(*mcp.TextContent)
	if !ok {
		t.Fatal("skill result lacks its text representation")
	}
	expected, err := json.Marshal(map[string][]agentpack.SessionSkillEvidence{"skills": want})
	if err != nil {
		t.Fatal(err)
	}
	for _, raw := range [][]byte{payload, []byte(text.Text)} {
		var got, expectedFields any
		if json.Unmarshal(raw, &got) != nil || json.Unmarshal(expected, &expectedFields) != nil || !reflect.DeepEqual(got, expectedFields) {
			t.Fatal("skill result differed from the reviewed evidence contract")
		}
	}
}

func TestSkillSessionDiscoveryAndExactLookup(t *testing.T) {
	options, want := skillFixture(t, skillFixtureRoot(t))
	want[0].Installed = agentpack.SessionSkillPrivateOverride
	options.reader.Loader = agentpack.NativeSkillLoader{
		Runtime: options.scope.Runtime, ProfileID: options.scope.ProfileID,
		Owner: fixtureSkillLoader(func(_ context.Context, offer agentpack.SkillOfferBinding, targets []agentpack.NativeSkillTarget) (agentpack.NativeSkillSessionReceipt, error) {
			if len(targets) != 1 || targets[0].Name != want[0].Ref.Name || offer.Authorization.Scope != options.scope {
				t.Error("native loader received a different session or skill")
			}
			return agentpack.NativeSkillSessionReceipt{Binding: offer, Skills: []agentpack.NativeSessionSkill{{
				Name: want[0].Ref.Name, Installed: agentpack.NativeSkillObservation{Kind: agentpack.NativeSkillPrivateOverride},
			}}}, nil
		}),
	}
	client := connectSkillFixture(t, fixedTestBinding, &options)
	list := requireSkillTools(t, client, activityToolName, skillToolName, serviceHealthTool)
	raw, err := json.Marshal(list.Tools[1].InputSchema)
	if err != nil || !strings.Contains(string(raw), `"name"`) || !strings.Contains(string(raw), `"additionalProperties":false`) {
		t.Fatal("skill discovery did not declare the exact-name selector")
	}

	for _, args := range []string{"", `{}`, `{"name":"fixture-skill"}`} {
		requireSkillEvidence(t, callSkill(t, client, args), want)
	}
	for _, name := range []string{"fixture", "unknown-skill"} {
		requireSkillEvidence(t, callSkill(t, client, `{"name":"`+name+`"}`), []agentpack.SessionSkillEvidence{})
	}
}

func TestSkillSessionRequiresGrantAndMatchingActivityBinding(t *testing.T) {
	fixture, _ := skillFixture(t, skillFixtureRoot(t))
	for _, test := range []struct {
		name string
		edit func(*skillSession)
	}{
		{"missing authority", func(s *skillSession) { s.reader.Authority = nil }},
		{"missing release owner", func(s *skillSession) { s.reader.Releases = nil }},
		{"missing session", func(s *skillSession) { s.scope.SessionID = "" }},
		{"peer actor", func(s *skillSession) { s.scope.ActorID = "fixture-peer" }},
		{"peer Box", func(s *skillSession) { s.scope.BoxID = "fixture_peer" }},
		{"different grant", func(s *skillSession) {
			scope := s.scope
			scope.SessionID = "fixture-peer-session"
			s.reader.Authority = fixtureSkillAuthority(func(context.Context, agentpack.SkillSessionScope) (agentpack.SkillSessionAuthorization, error) {
				return agentpack.SkillSessionAuthorization{Scope: scope, Revision: "fixture-peer-read"}, nil
			})
		}},
	} {
		t.Run(test.name, func(t *testing.T) {
			options := fixture
			test.edit(&options)
			client := connectSkillFixture(t, fixedTestBinding, &options)
			requireSkillTools(t, client, activityToolName, serviceHealthTool)
			if _, err := client.CallTool(t.Context(), &mcp.CallToolParams{Name: skillToolName}); err == nil ||
				strings.Contains(err.Error(), skillToolName) {
				t.Fatal("a client could address the unregistered skill tool")
			}
		})
	}

	load := func() (binding, error) { return binding{}, errors.New(privateMarker) }
	server, err := newServer(t.Context(), localclient.Client{}, load, &fixture)
	if server != nil || !errors.Is(err, errBinding) || strings.Contains(err.Error(), privateMarker) {
		t.Fatal("missing Activity binding did not prevent server startup with a safe diagnostic")
	}
}

func TestSkillSessionRejectsInvalidArgumentsBeforeReading(t *testing.T) {
	options, _ := skillFixture(t, skillFixtureRoot(t))
	authority := options.reader.Authority
	var grants atomic.Int32
	options.reader.Authority = fixtureSkillAuthority(func(ctx context.Context, scope agentpack.SkillSessionScope) (agentpack.SkillSessionAuthorization, error) {
		grants.Add(1)
		return authority.AuthorizeSkillSessionRead(ctx, scope)
	})
	client := connectSkillFixture(t, fixedTestBinding, &options)
	for _, test := range []struct{ name, args string }{
		{"array", `[true]`},
		{"null", `{"name":null}`},
		{"number", `{"name":42}`},
		{"empty name", `{"name":""}`},
		{"case folded key", `{"Name":"fixture-skill"}`},
		{"case folded value", `{"name":"Fixture-Skill"}`},
		{"wildcard", `{"name":"fixture/*"}`},
		{"trailing hyphen", `{"name":"fixture-"}`},
		{"duplicate", `{"name":"fixture-skill","name":"fixture-other"}`},
		{"extra selector", `{"name":"fixture-skill","box_id":"` + privateMarker + `"}`},
		{"unknown key", `{"` + privateMarker + `":"fixture-skill"}`},
		{"long name", `{"name":"` + strings.Repeat("x", maxSkillName+1) + `"}`},
		{"oversize arguments", `{"name":"` + strings.Repeat("x", maxSkillArgs) + `"}`},
	} {
		t.Run(test.name, func(t *testing.T) {
			checkToolError(t, callSkill(t, client, test.args), "request.invalid_query")
		})
	}
	for _, field := range []string{"actor_id", "box_id", "runtime", "profile_id", "session_id", "audience", "path"} {
		checkToolError(t, callSkill(t, client, `{"`+field+`":"`+privateMarker+`"}`), "request.invalid_query")
	}
	if grants.Load() != 1 {
		t.Fatal("invalid input reached the native session owner after registration")
	}
	if _, err := client.CallTool(t.Context(), &mcp.CallToolParams{Name: privateMarker}); err == nil ||
		strings.Contains(err.Error(), privateMarker) {
		t.Fatal("unknown tool name was accepted or echoed")
	}
}

func TestSkillBindingReplacementInvalidatesReusedConnection(t *testing.T) {
	options, want := skillFixture(t, skillFixtureRoot(t))
	parent, file := bindingFixture(t)
	load := func() (binding, error) { return loadFixtureBinding(parent) }
	client := connectSkillFixture(t, load, &options)
	requireSkillTools(t, client, activityToolName, skillToolName, serviceHealthTool)
	requireSkillEvidence(t, callSkill(t, client, "{}"), want)

	replacement := file + "-replacement"
	writeTestBinding(t, replacement, fixtureBinding)
	mustChangeFixture(t, os.Rename(replacement, file))
	requireSkillTools(t, client, activityToolName, serviceHealthTool)
	checkToolError(t, callSkill(t, client, "{}"), "skill.scope_denied")

	fresh := connectSkillFixture(t, load, &options)
	requireSkillTools(t, fresh, activityToolName, skillToolName, serviceHealthTool)
	requireSkillEvidence(t, callSkill(t, fresh, "{}"), want)

	writeTestBinding(t, file, strings.Replace(fixtureBinding, testBox, "fixture_peer", 1))
	requireSkillTools(t, fresh, activityToolName, serviceHealthTool)
	checkToolError(t, callSkill(t, fresh, "{}"), "skill.scope_denied")
	mustChangeFixture(t, os.Remove(file))
	checkToolError(t, callSkill(t, fresh, "{}"), "skill.scope_denied")
}

func TestSkillGrantChangeDuringReadDiscardsResults(t *testing.T) {
	for _, mode := range []string{"revocation", "new grant revision", "binding change"} {
		t.Run(mode, func(t *testing.T) {
			options, _ := skillFixture(t, skillFixtureRoot(t))
			authority := options.reader.Authority
			var changed atomic.Bool
			options.reader.Authority = fixtureSkillAuthority(func(ctx context.Context, scope agentpack.SkillSessionScope) (agentpack.SkillSessionAuthorization, error) {
				grant, err := authority.AuthorizeSkillSessionRead(ctx, scope)
				if changed.Load() {
					switch mode {
					case "revocation":
						return agentpack.SkillSessionAuthorization{}, errors.New(privateMarker)
					case "new grant revision":
						grant.Revision = "fixture-read-2"
					}
				}
				return grant, err
			})
			load := func() (binding, error) {
				current, err := fixedTestBinding()
				if changed.Load() && mode == "binding change" {
					current.inode++
				}
				return current, err
			}
			options.reader.Loader = agentpack.NativeSkillLoader{
				Runtime: options.scope.Runtime, ProfileID: options.scope.ProfileID,
				Owner: fixtureSkillLoader(func(_ context.Context, offer agentpack.SkillOfferBinding, _ []agentpack.NativeSkillTarget) (agentpack.NativeSkillSessionReceipt, error) {
					changed.Store(true)
					return agentpack.NativeSkillSessionReceipt{Binding: offer}, nil
				}),
			}
			client := connectSkillFixture(t, load, &options)
			requireSkillTools(t, client, activityToolName, skillToolName, serviceHealthTool)
			checkToolError(t, callSkill(t, client, "{}"), "skill.scope_denied")
			if !changed.Load() {
				t.Fatal("request did not reach the native loader")
			}
			requireSkillTools(t, client, activityToolName, serviceHealthTool)
			checkToolError(t, callSkill(t, client, "{}"), "skill.scope_denied")
		})
	}
}

func TestSkillGrantChangeDuringDiscoveryHidesTool(t *testing.T) {
	options, _ := skillFixture(t, skillFixtureRoot(t))
	authority := options.reader.Authority
	var reads atomic.Int32
	options.reader.Authority = fixtureSkillAuthority(func(ctx context.Context, scope agentpack.SkillSessionScope) (agentpack.SkillSessionAuthorization, error) {
		if reads.Add(1) > 2 {
			return agentpack.SkillSessionAuthorization{}, errors.New(privateMarker)
		}
		return authority.AuthorizeSkillSessionRead(ctx, scope)
	})
	client := connectSkillFixture(t, fixedTestBinding, &options)
	requireSkillTools(t, client, activityToolName, serviceHealthTool)
	if reads.Load() != 3 {
		t.Fatal("discovery did not check both sides of the grant change")
	}
	checkToolError(t, callSkill(t, client, "{}"), "skill.scope_denied")
}

func TestSkillOfferRotationDiscardsInFlightEvidence(t *testing.T) {
	options, want := skillFixture(t, skillFixtureRoot(t))
	want[0].Installed = agentpack.SessionSkillAbsent
	release := options.reader.Releases
	var loads atomic.Int32
	options.reader.Releases = fixtureSkillRelease(func(ctx context.Context, grant agentpack.SkillSessionAuthorization, pack agentpack.SkillPackVersion) (agentpack.ReviewedSkillOffer, error) {
		offer, err := release.ReadReviewedSkillOffer(ctx, grant, pack)
		if loads.Load() >= 2 {
			offer.Binding.Revision = "fixture-offer-2"
		}
		return offer, err
	})
	options.reader.Loader = agentpack.NativeSkillLoader{
		Runtime: options.scope.Runtime, ProfileID: options.scope.ProfileID,
		Owner: fixtureSkillLoader(func(_ context.Context, offer agentpack.SkillOfferBinding, _ []agentpack.NativeSkillTarget) (agentpack.NativeSkillSessionReceipt, error) {
			loads.Add(1)
			return agentpack.NativeSkillSessionReceipt{Binding: offer, Skills: []agentpack.NativeSessionSkill{{
				Name: want[0].Ref.Name, Installed: agentpack.NativeSkillObservation{Kind: agentpack.NativeSkillAbsent},
			}}}, nil
		}),
	}
	client := connectSkillFixture(t, fixedTestBinding, &options)
	requireSkillEvidence(t, callSkill(t, client, "{}"), want)
	requireSkillEvidence(t, callSkill(t, client, "{}"), []agentpack.SessionSkillEvidence{})
	requireSkillEvidence(t, callSkill(t, client, "{}"), want)
}

func TestSkillCancellationReachesNativeLoader(t *testing.T) {
	options, _ := skillFixture(t, skillFixtureRoot(t))
	started, cancelled := make(chan struct{}), make(chan struct{})
	options.reader.Loader = agentpack.NativeSkillLoader{
		Runtime: options.scope.Runtime, ProfileID: options.scope.ProfileID,
		Owner: fixtureSkillLoader(func(ctx context.Context, _ agentpack.SkillOfferBinding, _ []agentpack.NativeSkillTarget) (agentpack.NativeSkillSessionReceipt, error) {
			close(started)
			<-ctx.Done()
			close(cancelled)
			return agentpack.NativeSkillSessionReceipt{}, ctx.Err()
		}),
	}
	client := connectSkillFixture(t, fixedTestBinding, &options)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan error, 1)
	go func() {
		_, err := client.CallTool(ctx, &mcp.CallToolParams{Name: skillToolName})
		done <- err
	}()
	select {
	case <-started:
	case <-time.After(3 * time.Second):
		t.Fatal("native loader did not start")
	}
	cancel()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("call cancellation: %v", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("skill call did not cancel")
	}
	select {
	case <-cancelled:
	case <-time.After(3 * time.Second):
		t.Fatal("native loader did not observe cancellation")
	}
}

func TestSkillReadErrorsAreRedactedAndActivityStillServes(t *testing.T) {
	options, _ := skillFixture(t, skillFixtureRoot(t))
	options.reader.ReleaseRoot.Path = filepath.Join(options.reader.ReleaseRoot.Path, privateMarker)
	api := unixFixture(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/actors/"+testActor {
			writeFixtureActor(t, w, r, testActor, "active")
			return
		}
		response.WriteJSON(w, http.StatusOK, response.Success("", observation.Interval{Version: observation.IntervalVersion}))
	}))
	server, err := newServer(t.Context(), api, fixedTestBinding, &options)
	if err != nil {
		t.Fatal(err)
	}
	client := connectFixture(t, server)
	checkToolError(t, callSkill(t, client, "{}"), "skill.unavailable")
	if result := callActivity(t, client, testArgs); result.IsError || result.StructuredContent == nil {
		t.Fatal("skill inventory failure disrupted Activity on the same connection")
	}
}

func TestSkillResponseLimitStillAllowsExactLookup(t *testing.T) {
	root := skillFixtureRoot(t)
	var manifestRows, catalogueRows strings.Builder
	for i := range 60 {
		name := fmt.Sprintf("fixture-%02d-%s", i, strings.Repeat("x", 45))
		path := "skills/" + name
		mustChangeFixture(t, os.MkdirAll(filepath.Join(root, path, "agents"), 0o700))
		text := "---\nname: " + name + "\ndescription: Synthetic size fixture.\n---\n"
		mustChangeFixture(t, os.WriteFile(filepath.Join(root, path, "SKILL.md"), []byte(text), 0o600))
		metadata := "interface:\n  display_name: Fixture Skill\n  short_description: Synthetic size fixture\n  default_prompt: Use $" + name + ".\n"
		mustChangeFixture(t, os.WriteFile(filepath.Join(root, path, "agents", "openai.yaml"), []byte(metadata), 0o600))
		fmt.Fprintf(&manifestRows, "  - {name: %s, path: %s, version: 1.0.0, visibility: shared_core, hash: release-generated}\n", name, path)
		fmt.Fprintf(&catalogueRows, "  - {name: %s, version: 1.0.0, status: accepted, visibility: shared_core, intended_roles: [project-agent], safety_class: inspect, positive_triggers: [Read.], negative_triggers: [Write.]}\n", name)
	}
	manifest := filepath.Join(root, "manifest.yaml")
	data, err := os.ReadFile(manifest)
	mustChangeFixture(t, err)
	mustChangeFixture(t, os.WriteFile(manifest, []byte(strings.Replace(string(data), "templates: []", manifestRows.String()+"templates: []", 1)), 0o600))
	catalogue := filepath.Join(root, "catalogue.yaml")
	data, err = os.ReadFile(catalogue)
	mustChangeFixture(t, err)
	mustChangeFixture(t, os.WriteFile(catalogue, append(data, catalogueRows.String()...), 0o600))

	options, want := skillFixture(t, root)
	client := connectSkillFixture(t, fixedTestBinding, &options)
	checkToolError(t, callSkill(t, client, "{}"), "skill.response_limit")
	requireSkillEvidence(t, callSkill(t, client, `{"name":"`+want[0].Ref.Name+`"}`), want[:1])
}
