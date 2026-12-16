package server

import (
	"testing"

	"github.com/Autumn-27/artex/traffic"
)

func TestResolveContainerUpstreamFailsClosedForUnresolvedRoute(t *testing.T) {
	s := &Server{}
	rt := s.ensureRouteRuntime()
	rt.routes["task:9"] = ContainerProxyRoute{Scope: "task", OwnerID: "9", Mode: "proxy"}

	u, ok := s.resolveContainerUpstream(traffic.SourceIdentity{Scope: "task", OwnerID: "9"})
	if !ok || !traffic.IsBlockedUpstream(u) {
		t.Fatalf("unresolved proxy route = (%v, %v), want BlockedUpstream", u, ok)
	}
	if u, ok := s.resolveContainerUpstream(traffic.SourceIdentity{Scope: "task", OwnerID: "other"}); ok || u != nil {
		t.Fatalf("unrouted task = (%v, %v), want inherit", u, ok)
	}
}
