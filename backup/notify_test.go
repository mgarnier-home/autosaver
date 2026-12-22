package backup

import (
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"
)

func TestNotification(t *testing.T) {
	sum := &summary{
		StartedAt:   time.Date(2026, 12, 19, 1, 0, 0, 0, time.UTC),
		Duration:    12*time.Minute + 400*time.Millisecond,
		SourceBytes: 20 << 30,
		SentBytes:   300 << 20,
		Files:       1234,
		Snapshots:   15,
	}

	title, message, tags := notification("atlas", sum, nil)
	if title != "Sauvegarde atlas réussie" || tags != "white_check_mark" {
		t.Errorf("titre : %q %q", title, tags)
	}
	want := "Envoyé : 300,0 Mo (lu 20,0 Go)\nDurée : 12m0s\nFichiers : 1234, snapshots : 15\n19/12/2026 02:00"
	if message != want {
		t.Errorf("message :\n%s\nattendu :\n%s", message, want)
	}

	sum.Warnings = []string{"immich (athena) : arrêt impossible, sauvegarde à chaud : timeout"}
	title, message, tags = notification("atlas", sum, nil)
	if title != "Sauvegarde atlas réussie avec alertes" || tags != "warning" ||
		!strings.HasSuffix(message, "\n⚠️ immich (athena) : arrêt impossible, sauvegarde à chaud : timeout\n19/12/2026 02:00") {
		t.Errorf("succès avec alertes : %q %q\n%s", title, tags, message)
	}

	sum.Warnings = nil
	title, message, _ = notification("atlas", sum, &stepError{step: "prepare", err: errors.New("connection refused")})
	if title != "Sauvegarde atlas échouée" {
		t.Errorf("titre : %q", title)
	}
	for _, part := range []string{"Raison : connection refused", "Étape : accès au dépôt", "Durée : 12m0s"} {
		if !strings.Contains(message, part) {
			t.Errorf("message sans %q :\n%s", part, message)
		}
	}
	if !strings.HasSuffix(message, "\n19/12/2026 02:00") {
		t.Errorf("la date doit être la dernière ligne :\n%s", message)
	}

	// Un snapshot raté n'est pas une étape : pas de ligne « Étape ».
	if _, message, _ = notification("atlas", sum, fmt.Errorf("immich (athena) : broken pipe")); strings.Contains(message, "Étape") {
		t.Errorf("étape inventée :\n%s", message)
	}
}

func TestFormatBytes(t *testing.T) {
	for n, want := range map[int64]string{0: "0 o", 1023: "1023 o", 1536: "1,5 Ko", 5 << 40: "5,0 To"} {
		if got := formatBytes(n); got != want {
			t.Errorf("formatBytes(%d) = %q, attendu %q", n, got, want)
		}
	}
}
