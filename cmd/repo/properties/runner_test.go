package properties

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/google/go-github/v93/github"
	"github.com/stretchr/testify/require"
)

const valuesPath = "/repos/giantswarm/my-repo/properties/values"

func fakeGitHub(t *testing.T, current string) (*github.Client, *[]string) {
	t.Helper()
	var patches []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		require.Equal(t, valuesPath, r.URL.Path)
		switch r.Method {
		case http.MethodGet:
			_, _ = io.WriteString(w, current)
		case http.MethodPatch:
			body, _ := io.ReadAll(r.Body)
			patches = append(patches, string(body))
			w.WriteHeader(http.StatusNoContent)
		default:
			t.Errorf("unexpected method %s", r.Method)
		}
	}))
	t.Cleanup(srv.Close)
	gh, err := github.NewClient(github.WithHTTPClient(srv.Client()), github.WithURLs(new(srv.URL+"/"), nil))
	require.NoError(t, err)
	return gh, &patches
}

func TestReconcileProperties(t *testing.T) {
	desired := []property{{Name: "Owner", Value: "team-a"}, {Name: "Tier", Value: "gold"}}

	t.Run("drift without update writes nothing", func(t *testing.T) {
		gh, patches := fakeGitHub(t, `[{"property_name":"Owner","value":"team-b"},{"property_name":"Tier","value":"gold"}]`)
		var out bytes.Buffer
		require.NoError(t, reconcileProperties(context.Background(), gh, &out, "giantswarm", "my-repo", desired, false))
		require.Empty(t, *patches)
		require.Contains(t, out.String(), `Owner: "team-b" -> "team-a"`)
		require.Contains(t, out.String(), `Tier: "gold", in sync`)
	})

	t.Run("update writes only drifted values", func(t *testing.T) {
		gh, patches := fakeGitHub(t, `[{"property_name":"Owner","value":null},{"property_name":"Tier","value":"gold"}]`)
		var out bytes.Buffer
		require.NoError(t, reconcileProperties(context.Background(), gh, &out, "giantswarm", "my-repo", desired, true))
		require.Len(t, *patches, 1)
		var body struct {
			Properties []github.CustomPropertyValue `json:"properties"`
		}
		require.NoError(t, json.Unmarshal([]byte((*patches)[0]), &body))
		require.Equal(t, []github.CustomPropertyValue{{PropertyName: "Owner", Value: "team-a"}}, body.Properties)
	})

	t.Run("in sync writes nothing", func(t *testing.T) {
		gh, patches := fakeGitHub(t, `[{"property_name":"Owner","value":"team-a"},{"property_name":"Tier","value":"gold"}]`)
		require.NoError(t, reconcileProperties(context.Background(), gh, io.Discard, "giantswarm", "my-repo", desired, true))
		require.Empty(t, *patches)
	})

	t.Run("empty value clears the property", func(t *testing.T) {
		gh, patches := fakeGitHub(t, `[{"property_name":"Owner","value":"team-a"}]`)
		require.NoError(t, reconcileProperties(context.Background(), gh, io.Discard, "giantswarm", "my-repo", []property{{Name: "Owner"}}, true))
		require.Len(t, *patches, 1)
		require.JSONEq(t, `{"properties":[{"property_name":"Owner","value":null}]}`, (*patches)[0])
	})
}

func TestParseSet(t *testing.T) {
	props, err := parseSet([]string{"Owner=team-a", "Note=a=b", "Empty="})
	require.NoError(t, err)
	require.Equal(t, []property{{"Owner", "team-a"}, {"Note", "a=b"}, {"Empty", ""}}, props)

	for _, bad := range [][]string{{"Owner"}, {"=x"}, {"Owner=a", "Owner=b"}} {
		_, err := parseSet(bad)
		require.True(t, IsInvalidFlag(err), "%v", bad)
	}
}
