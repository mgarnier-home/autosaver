package external

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"github.com/mgarnier-home/utils/common"
)

// SendNotification publie en JSON plutôt qu'avec ntfy.SendNotification d'utils : celui-ci ajoute la
// date au titre, et les en-têtes HTTP passent mal les accents.
func SendNotification(title, message string, tags []string) error {
	server := strings.TrimSuffix(common.GetEnv("NTFY_SERVER", ""), "/")
	topic := strings.TrimPrefix(common.GetEnv("NTFY_TOPIC", ""), "/")
	if server == "" || topic == "" {
		return errors.New("invalid ntfy configuration")
	}

	body, err := json.Marshal(map[string]any{"topic": topic, "title": title, "message": message, "tags": tags})
	if err != nil {
		return err
	}

	resp, err := http.Post("http://"+server, "application/json", bytes.NewReader(body))
	if err != nil {
		return fmt.Errorf("failed to send ntfy notification to %s: %w", server, err)
	}
	defer resp.Body.Close()

	if resp.StatusCode >= 400 {
		return fmt.Errorf("failed to send ntfy notification to %s: status %d", server, resp.StatusCode)
	}
	return nil
}
