package external

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"mgarnier11.fr/go/autosaver/config"
)

func TestStackAction(t *testing.T) {
	var gotPath, gotService string
	trailers := map[string]string{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath, gotService = r.URL.Path, r.URL.Query().Get("service")
		if len(trailers) > 0 {
			w.Header().Set("Trailer", "X-Exit-Status, X-Exit-Error")
		}
		fmt.Fprintln(w, "docker compose stop") // le corps part avant le statut
		w.(http.Flusher).Flush()
		for k, v := range trailers {
			w.Header().Set(k, v)
		}
	}))
	defer srv.Close()

	target := config.StopConfig{Host: "apollon", Stack: "network", Service: "authelia"}

	trailers = map[string]string{"X-Exit-Status": "0"}
	if err := StackAction(srv.URL, target, "stop"); err != nil {
		t.Errorf("succès refusé : %v", err)
	}
	if gotPath != "/network apollon stop/exec" || gotService != "authelia" {
		t.Errorf("requête %q service %q", gotPath, gotService)
	}

	trailers = map[string]string{"X-Exit-Status": "1", "X-Exit-Error": "no such host"}
	if err := StackAction(srv.URL, target, "start"); err == nil || !strings.Contains(err.Error(), "no such host") {
		t.Errorf("échec non remonté : %v", err)
	}

	trailers = map[string]string{}
	if err := StackAction(srv.URL, target, "start"); err == nil {
		t.Error("une réponse sans trailer doit compter comme un échec")
	}
}
