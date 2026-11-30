package discordsignup

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// A limit above the maximum used to come back as a 200 with the default page
// (100 rosters, 500 updates), and a limit that was not a number was read as no
// limit, so a caller asking for more than the maximum got fewer rows than
// exist with nothing saying so.
func TestListRoutesRefuseALimitAboveTheMaximumOrNotANumber(t *testing.T) {
	srv, _, store := testServer(t)
	event, err := store.CreateEvent(Event{GuildID: "g1", ChannelID: "board", Name: "Bowling", StartsAt: 1900000000})
	if err != nil {
		t.Fatal(err)
	}
	type route struct {
		name    string
		handler http.HandlerFunc
		maximum string
		over    string
	}
	routes := []route{
		{"GET /api/events", srv.handleListEvents, "500", "501"},
		{"GET /api/events/{id}/history", srv.handleHistory, "1000", "1001"},
	}
	for _, r := range routes {
		for _, bad := range []string{r.over, "-1", "abc", "5e2"} {
			request := httptest.NewRequest(http.MethodGet, "/x?limit="+bad, nil)
			request.SetPathValue("id", "1")
			recorder := httptest.NewRecorder()
			r.handler(recorder, request)
			if recorder.Code != http.StatusBadRequest {
				t.Errorf("%s limit=%s = %d, want 400: %s", r.name, bad, recorder.Code, recorder.Body)
			}
			if bad == r.over && !strings.Contains(recorder.Body.String(), "at most "+r.maximum) {
				t.Errorf("%s limit=%s does not name the maximum: %s", r.name, bad, recorder.Body)
			}
		}
		for _, good := range []string{"", r.maximum} {
			request := httptest.NewRequest(http.MethodGet, "/x?limit="+good, nil)
			request.SetPathValue("id", "1")
			recorder := httptest.NewRecorder()
			r.handler(recorder, request)
			if recorder.Code != http.StatusOK {
				t.Errorf("%s limit=%q = %d, want 200: %s", r.name, good, recorder.Code, recorder.Body)
			}
		}
	}
	if _, err := store.ListEvents("", "", 501); !errors.Is(err, ErrInvalidEvent) {
		t.Errorf("ListEvents(501) err = %v, want ErrInvalidEvent", err)
	}
	if _, err := store.History(event.ID, 1001); !errors.Is(err, ErrInvalidEvent) {
		t.Errorf("History(1001) err = %v, want ErrInvalidEvent", err)
	}
}
