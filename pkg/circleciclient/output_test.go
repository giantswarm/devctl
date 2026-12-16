package circleciclient

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// TestFailedStepsOutputMaxOutputBytes: MaxOutputBytes keeps the end of the
// failed steps' output, from a whole line on, and names the bytes it cut.
func TestFailedStepsOutputMaxOutputBytes(t *testing.T) {
	var messages []string
	for i := range 1000 {
		messages = append(messages, fmt.Sprintf(`{"message":"line %04d\n"}`, i))
	}
	var server *httptest.Server
	server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v1.1/project/github/o/r/7":
			_, _ = fmt.Fprintf(w, `{"steps":[{"actions":[{"failed":true,"output_url":%q}]}]}`, server.URL+"/output")
		case "/output":
			_, _ = fmt.Fprint(w, "["+strings.Join(messages, ",")+"]")
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	for name, tt := range map[string]struct {
		max  int
		want string
	}{
		"all": {},
		// The last 25 bytes start within line 0997, which goes whole.
		"the last 25": {max: 25, want: "[... 9980 bytes cut ...]\nline 0998\nline 0999\n"},
	} {
		t.Run(name, func(t *testing.T) {
			client, err := New(Config{Anonymous: true, BaseURL: server.URL, MaxOutputBytes: tt.max})
			if err != nil {
				t.Fatal(err)
			}
			output, err := client.FailedStepsOutput(context.Background(), "o", "r", 7)
			if err != nil {
				t.Fatal(err)
			}
			if tt.max == 0 {
				if len(output) != 10000 || !strings.HasSuffix(output, "line 0999\n") {
					t.Errorf("want all 10000 bytes, got %d", len(output))
				}
				return
			}
			if output != tt.want {
				t.Errorf("got %q, want %q", output, tt.want)
			}
		})
	}
}
