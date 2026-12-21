package httpapi

import (
	"context"
	"net/http/httptest"
	"testing"

	"loom.local/loom/internal/localclient"
)

func TestSharedWorkUnixPeer(t *testing.T) {
	operator, agents, other := uint32(200), uint32(201), uint32(202)
	for _, test := range []struct {
		name      string
		local     bool
		uid       *uint32
		profiles  []string
		bearer    bool
		collision bool
		principal string
		label     string
	}{
		{name: "operator", local: true, uid: &operator, principal: "operator", label: "operator"},
		{name: "bare agent", local: true, uid: &agents, principal: "agents", label: "agents"},
		{name: "future agent", local: true, uid: &agents, profiles: []string{"new-specialist"}, principal: "agents", label: "new-specialist"},
		{name: "operator label ignored", local: true, uid: &agents, profiles: []string{"operator"}, principal: "agents", label: "agents"},
		{name: "owner label ignored", local: true, uid: &agents, profiles: []string{"owner"}, principal: "agents", label: "agents"},
		{name: "duplicate label ignored", local: true, uid: &agents, profiles: []string{"mina", "tyler"}, principal: "agents", label: "agents"},
		{name: "malformed label ignored", local: true, uid: &agents, profiles: []string{"bad label"}, principal: "agents", label: "agents"},
		{name: "shared UID cannot administer", local: true, uid: &agents, collision: true, principal: "agents", label: "agents"},
		{name: "unconfigured UID", local: true, uid: &other, profiles: []string{"mina"}},
		{name: "unverified Unix peer", local: true, profiles: []string{"mina"}},
		{name: "TCP cannot assert agent peer", uid: &agents, profiles: []string{"mina"}},
		{name: "bearer cannot assert operator peer", local: true, uid: &operator, bearer: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			operatorUID := &operator
			if test.collision {
				operatorUID = &agents
			}
			s := Server{services: Services{WorkOperatorUID: operatorUID, WorkAgentsUID: &agents}}
			req := httptest.NewRequest("GET", "/v1/tasks", nil)
			ctx := context.WithValue(req.Context(), localFileTransportKey{}, test.local)
			if test.uid != nil {
				ctx = context.WithValue(ctx, localPeerUIDKey{}, *test.uid)
			}
			req = req.WithContext(ctx)
			for _, name := range test.profiles {
				req.Header.Add(localclient.WorkProfileHeader, name)
			}
			if test.bearer {
				req.Header.Set("Authorization", "Bearer fixture")
			}
			actor, err := s.localWorkActor(req)
			if (err == nil) != (test.principal != "") || actor.Principal != test.principal || actor.Label != test.label {
				t.Fatalf("got %+v (%v), want principal=%q label=%q", actor, err, test.principal, test.label)
			}
			if allowed := s.workOperatorPeer(req); allowed != (test.principal == "operator") {
				t.Fatalf("unexpected device administration=%v", allowed)
			}
		})
	}
}
