package external

import (
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"time"

	"mgarnier11.fr/go/autosaver/config"
)

var orchestratorClient = &http.Client{Timeout: 5 * time.Minute}

// StackAction lance `<stack> <host> <action>` (stop ou start) par l'API d'orchestrator-cli.
// Le corps arrive en flux et le code HTTP part avant la fin de la commande : seul le trailer
// X-Exit-Status dit si elle a réussi, et son absence (ancienne version) compte comme un échec.
func StackAction(baseURL string, target config.StopConfig, action string) error {
	command := fmt.Sprintf("%s %s %s", target.Stack, target.Host, action)
	u := baseURL + "/" + url.PathEscape(command) + "/exec"
	if target.Service != "" {
		u += "?service=" + url.QueryEscape(target.Service)
	}

	resp, err := orchestratorClient.Get(u)
	if err != nil {
		return fmt.Errorf("orchestrator: %w", err)
	}
	defer resp.Body.Close()

	// Les trailers ne sont lisibles qu'une fois le corps entièrement lu.
	if _, err := io.Copy(io.Discard, resp.Body); err != nil {
		return fmt.Errorf("orchestrator: reading response: %w", err)
	}
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("orchestrator: HTTP %d", resp.StatusCode)
	}
	switch status := resp.Trailer.Get("X-Exit-Status"); status {
	case "0":
		return nil
	case "":
		return errors.New("orchestrator: no exit status (orchestrator-cli 5.2.0 or later required)")
	default:
		return fmt.Errorf("orchestrator: %s failed: %s", command, resp.Trailer.Get("X-Exit-Error"))
	}
}
