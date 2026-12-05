package endpoints

import (
	"context"
	"errors"
	"testing"
	"web-crawler/internal/auth"
	"web-crawler/internal/llm"
)

// fakeClients gives the users in own an endpoint of their own.
type fakeClients struct {
	own map[string]bool
	err error
}

func (f fakeClients) Client(_ context.Context, userID string) (llm.Client, bool, error) {
	if f.err != nil {
		return nil, false, f.err
	}

	if f.own[userID] {
		return &named{name: "theirs"}, true, nil
	}

	return nil, false, nil
}

func TestTheRouterSaysWhoseRequestsGoToTheServersModel(t *testing.T) {
	ctx := context.Background()
	mine, theirs := auth.WithUser(ctx, auth.User{ID: "user-1"}), auth.WithUser(ctx, auth.User{ID: "user-2"})
	r := NewRouter(fakeClients{own: map[string]bool{"user-1": true}}, &named{name: "server-model"})

	if r.UsesServer(mine) {
		t.Error("a user with an endpoint of their own uses the server's model")
	}

	if !r.UsesServer(theirs) || !r.UsesServer(ctx) {
		t.Error("a user without one, or no user, does not use the server's model")
	}

	if !NewRouter(nil, &named{name: "server-model"}).UsesServer(mine) {
		t.Error("with no endpoints of users, a request does not use the server's model")
	}

	if NewRouter(fakeClients{}, nil).UsesServer(theirs) {
		t.Error("a server with no model is said to use it")
	}

	if NewRouter(fakeClients{err: errors.New("db down")}, &named{name: "server-model"}).UsesServer(theirs) {
		t.Error("a request that cannot find its model is said to use the server's")
	}
}
