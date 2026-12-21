package config

import (
	"errors"
	"fmt"
	"log"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/ProtonMail/gopenpgp/v3/crypto"

	"github.com/mgarnier-home/utils/common"
)

type AppConfigFile struct {
	KeepAliveUrl string            `yaml:"keepAliveUrl"`
	FileName     string            `yaml:"fileName"`
	BackupSrc    string            `yaml:"backupSrc"`
	RemoteDest   *RemoteDestConfig `yaml:"remoteDest"`
	KeepDuration int               `yaml:"keepDuration"` // in days
	// RestorePath est recopié tel quel dans RESTORE.md : l'emplacement de BackupSrc sur l'hôte.
	RestorePath string       `yaml:"restorePath"`
	Exclude     []string     `yaml:"exclude"`
	Stops       []StopConfig `yaml:"stops"`
}

// StopConfig est un dossier copié pendant que sa stack (ou un seul de ses services) est arrêtée.
type StopConfig struct {
	Path    string `yaml:"path" json:"path"`
	Host    string `yaml:"host" json:"host"`
	Stack   string `yaml:"stack" json:"stack"`
	Service string `yaml:"service" json:"service,omitempty"`
	Notes   string `yaml:"notes" json:"-"`
}

// Label nomme la cible pour les logs, alertes et RESTORE.md : « immich (athena) ».
func (s StopConfig) Label() string {
	if s.Service != "" {
		return fmt.Sprintf("%s/%s (%s)", s.Stack, s.Service, s.Host)
	}
	return fmt.Sprintf("%s (%s)", s.Stack, s.Host)
}

// SameTarget compare la stack visée, pas le dossier.
func (s StopConfig) SameTarget(o StopConfig) bool {
	return s.Host == o.Host && s.Stack == o.Stack && s.Service == o.Service
}

type RemoteDestConfig struct {
	SSHHost string `yaml:"sshHost"`
	SSHPort int    `yaml:"sshPort"`
	SSHUser string `yaml:"sshUser"`
	SSHPath string `yaml:"sshPath"`
}

type AppEnvConfig struct {
	ServerPort     int
	ConfigFilePath string
	StatsFilePath  string
	SSHPrivateKey  string
	PublicKey      *crypto.Key
	// OrchestratorURL : API d'orchestrator-cli, jointe directement (pas par Traefik).
	OrchestratorURL string

	AppConfig *AppConfigFile
}

func getAppEnvConfig() (appEnvConfig *AppEnvConfig) {
	common.InitEnvFromFile()

	appEnvConfig = &AppEnvConfig{
		ServerPort:      common.GetEnv("SERVER_PORT", 8080),
		ConfigFilePath:  common.GetEnv("CONFIG_FILE_PATH", "./data/config.yaml"),
		SSHPrivateKey:   common.GetEnv("SSH_PRIVATE_KEY", ""),
		OrchestratorURL: strings.TrimSuffix(common.GetEnv("ORCHESTRATOR_URL", ""), "/"),
	}

	var err error
	appEnvConfig.AppConfig, err = common.ReadYamlFile[AppConfigFile](appEnvConfig.ConfigFilePath)
	if err != nil {
		log.Fatalf("Error reading config file: %v", err)
	}

	// Fichier d'état des stats à côté de la config : config-atlas.yml -> config-atlas.stats.json.
	appEnvConfig.StatsFilePath = strings.TrimSuffix(appEnvConfig.ConfigFilePath, filepath.Ext(appEnvConfig.ConfigFilePath)) + ".stats.json"

	appConfig := appEnvConfig.AppConfig
	if appConfig.FileName == "" || appConfig.BackupSrc == "" || appConfig.RemoteDest == nil {
		log.Fatalf("Invalid config file %s: fileName, backupSrc and remoteDest are required", appEnvConfig.ConfigFilePath)
	}

	if err := validate(appConfig, appEnvConfig.OrchestratorURL); err != nil {
		log.Fatalf("Invalid config file %s: %v", appEnvConfig.ConfigFilePath, err)
	}
	if appConfig.RestorePath == "" {
		appConfig.RestorePath = appConfig.BackupSrc
	}

	appEnvConfig.PublicKey, err = parsePublicKey(common.GetEnv("PGP_PUBLIC_KEY", ""))
	if err != nil {
		log.Fatalf("Invalid PGP_PUBLIC_KEY: %v", err)
	}

	if appEnvConfig.AppConfig.KeepDuration == 0 {
		appEnvConfig.AppConfig.KeepDuration = 14 // jours
	}

	return appEnvConfig
}

var Config *AppEnvConfig

func Load() {
	Config = getAppEnvConfig()
}

// parsePublicKey lit la clé publique armurée qui chiffre les archives. Une clé privée est refusée :
// elle n'a rien à faire sur les serveurs sauvegardés.
func parsePublicKey(armored string) (*crypto.Key, error) {
	if armored == "" {
		return nil, errors.New("missing")
	}
	// Une valeur d'env sur une ligne peut garder ses \n littéraux.
	key, err := crypto.NewKeyFromArmored(strings.ReplaceAll(armored, `\n`, "\n"))
	if err != nil {
		return nil, err
	}
	if key.IsPrivate() {
		return nil, errors.New("private key given, the public key is expected")
	}
	if !key.CanEncrypt(time.Now().Unix()) {
		return nil, errors.New("key cannot encrypt (expired, revoked or without encryption subkey)")
	}
	return key, nil
}

// forbiddenStacks ne s'arrêtent jamais : sans orchestrator-cli ni autosaver, rien ne les relancerait.
var forbiddenStacks = []string{"orchestrator", "backup"}

func validate(c *AppConfigFile, orchestratorURL string) error {
	for _, p := range c.Exclude {
		if err := checkRelPath(p); err != nil {
			return fmt.Errorf("exclude %q: %w", p, err)
		}
	}
	for i, s := range c.Stops {
		if err := checkRelPath(s.Path); err != nil {
			return fmt.Errorf("stops %q: %w", s.Path, err)
		}
		if s.Host == "" || s.Stack == "" {
			return fmt.Errorf("stops %q: host and stack are required", s.Path)
		}
		if slices.Contains(forbiddenStacks, s.Stack) {
			return fmt.Errorf("stops %q: stack %s must never be stopped", s.Path, s.Stack)
		}
		for _, o := range c.Stops[:i] {
			if Within(s.Path, o.Path) || Within(o.Path, s.Path) {
				return fmt.Errorf("stops %q and %q overlap", o.Path, s.Path)
			}
		}
		// Un exclude peut être dans un dossier de stops (ex. paperless/export), pas l'inverse.
		for _, e := range c.Exclude {
			if Within(s.Path, e) {
				return fmt.Errorf("stops %q is excluded by %q", s.Path, e)
			}
		}
	}
	if len(c.Stops) > 0 && orchestratorURL == "" {
		return errors.New("ORCHESTRATOR_URL is required when stops is set")
	}
	return nil
}

func checkRelPath(p string) error {
	if p == "" || filepath.IsAbs(p) || filepath.Clean(p) != p || p == "." || p == ".." || strings.HasPrefix(p, "../") {
		return errors.New("must be a clean relative path inside backupSrc")
	}
	return nil
}

// Within dit si path est base ou un chemin sous base (chemins relatifs propres).
func Within(path, base string) bool {
	return path == base || strings.HasPrefix(path, base+"/")
}
