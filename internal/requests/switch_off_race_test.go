package requests_test

import (
	"context"
	"testing"

	"github.com/vibarr/vibarr/internal/requests"
)

func TestRequestsSwitchedOffDuringSubmitStaysPending(t *testing.T) {
	svc, movieSvc, _ := newLibraryServices(t)
	ctx := context.Background()
	member := requests.Requester{UserID: 2, Username: "m", Role: "member", AutoApprove: true}

	calls := 0
	gates := requests.Gates{MemberRequestsEnabled: func(context.Context) bool {
		calls++
		return calls == 1 // on when the request arrives, off before it is approved
	}}
	res, err := svc.SubmitWorkflow(ctx, member, requests.CreateInput{MediaType: "movie", TMDBID: 11, Title: "Late Switch", Year: 2020}, gates)
	if err != nil {
		t.Fatal(err)
	}
	if res.AutoApproved || res.Request.Status != "pending" {
		t.Fatalf("request approved after the switch went off: %+v", res)
	}
	if list, _ := movieSvc.ListMovies(ctx); len(list) != 0 {
		t.Fatalf("library got %d titles from a request made while requests were off", len(list))
	}

	// With the switch on the same account is still approved at once.
	on := requests.Gates{MemberRequestsEnabled: func(context.Context) bool { return true }}
	res, err = svc.SubmitWorkflow(ctx, member, requests.CreateInput{MediaType: "movie", TMDBID: 12, Title: "Normal", Year: 2020}, on)
	if err != nil || !res.AutoApproved {
		t.Fatalf("auto-approve with requests on: %+v err=%v", res, err)
	}
}
