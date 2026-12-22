package config

import (
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/mgarnier-home/utils/common"
)

type AppConfigFile struct {
	KeepAliveUrl string `yaml:"keepAliveUrl"`
	BackupSrc    string `yaml:"backupSrc"`
	// Host nomme les snapshots (--host) : la rétention se fait par hôte, il ne doit pas changer.
	Host       string            `yaml:"host"`
	Repository *RepositoryConfig `yaml:"repository"`
	Retention  RetentionConfig   `yaml:"retention"`
	// RestorePaths donne, pour chaque dossier de premier niveau de BackupSrc, son emplacement sur
	// l'hôte. Recopié tel quel dans RESTORE.md, variables comprises.
	RestorePaths map[string]string `yaml:"restorePaths"`
	Exclude      []string          `yaml:"exclude"`
	Stops        []StopConfig      `yaml:"stops"`
}

// StopConfig : des dossiers sauvegardés pendant que leur stack (ou un seul de ses services) est
// arrêtée, dans un même snapshot.
type StopConfig struct {
	Paths   []string `yaml:"paths" json:"paths"`
	Host    string   `yaml:"host" json:"host"`
	Stack   string   `yaml:"stack" json:"stack"`
	Service string   `yaml:"service" json:"service,omitempty"`
	Notes   string   `yaml:"notes" json:"-"`
}

// Label nomme la cible pour les logs, alertes et RESTORE.md : « immich (athena) ».
func (s StopConfig) Label() string {
	if s.Service != "" {
		return fmt.Sprintf("%s/%s (%s)", s.Stack, s.Service, s.Host)
	}
	return fmt.Sprintf("%s (%s)", s.Stack, s.Host)
}

// SameTarget compare la stack visée, pas les dossiers.
func (s StopConfig) SameTarget(o StopConfig) bool {
	return s.Host == o.Host && s.Stack == o.Stack && s.Service == o.Service
}

// RepositoryConfig : dépôt restic joint en SFTP.
type RepositoryConfig struct {
	SSHHost string `yaml:"sshHost"`
	SSHPort int    `yaml:"sshPort"`
	SSHUser string `yaml:"sshUser"`
	Path    string `yaml:"path"` // relatif au dossier de connexion
}

// URL est l'adresse du dépôt pour restic ; un seul / avant Path le rend relatif au dossier de connexion.
func (r RepositoryConfig) URL() string {
	return fmt.Sprintf("sftp://%s@%s:%d/%s", r.SSHUser, r.SSHHost, r.SSHPort, r.Path)
}

type RetentionConfig struct {
	Daily   int `yaml:"daily"`
	Monthly int `yaml:"monthly"`
}

type AppEnvConfig struct {
	ServerPort     int
	ConfigFilePath string
	StatsFilePath  string
	SSHPrivateKey  string
	ResticPassword string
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
		ResticPassword:  common.GetEnv("RESTIC_PASSWORD", ""),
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
	if appEnvConfig.ResticPassword == "" || appEnvConfig.SSHPrivateKey == "" {
		log.Fatal("RESTIC_PASSWORD and SSH_PRIVATE_KEY are required")
	}
	if err := validate(appConfig, appEnvConfig.OrchestratorURL); err != nil {
		log.Fatalf("Invalid config file %s: %v", appEnvConfig.ConfigFilePath, err)
	}
	if err := checkSources(appConfig); err != nil {
		log.Fatalf("Invalid config file %s: %v", appEnvConfig.ConfigFilePath, err)
	}

	return appEnvConfig
}

var Config *AppEnvConfig

func Load() {
	Config = getAppEnvConfig()
}

// forbiddenStacks ne s'arrêtent jamais : sans orchestrator-cli ni autosaver, rien ne les relancerait.
var forbiddenStacks = []string{"orchestrator", "backup"}

// validate vérifie la config sans toucher au disque ; elle complète les valeurs par défaut.
func validate(c *AppConfigFile, orchestratorURL string) error {
	if c.Host == "" || !filepath.IsAbs(c.BackupSrc) {
		return errors.New("host and an absolute backupSrc are required")
	}
	if r := c.Repository; r == nil || r.SSHHost == "" || r.SSHUser == "" || r.Path == "" {
		return errors.New("repository.sshHost, sshUser and path are required")
	}
	if c.Repository.SSHPort == 0 {
		c.Repository.SSHPort = 22
	}
	if c.Retention.Daily == 0 {
		c.Retention.Daily = 7
	}
	if c.Retention.Monthly == 0 {
		c.Retention.Monthly = 12
	}
	if c.Retention.Daily < 0 || c.Retention.Monthly < 0 {
		return errors.New("retention values must be positive")
	}

	for _, p := range c.Exclude {
		if err := checkRelPath(p); err != nil {
			return fmt.Errorf("exclude %q: %w", p, err)
		}
	}
	var seen []string // chemins de stops déjà vus
	for _, s := range c.Stops {
		if len(s.Paths) == 0 || s.Host == "" || s.Stack == "" {
			return fmt.Errorf("stops %s: paths, host and stack are required", s.Label())
		}
		if slices.Contains(forbiddenStacks, s.Stack) {
			return fmt.Errorf("stops %s: stack %s must never be stopped", s.Label(), s.Stack)
		}
		for _, p := range s.Paths {
			if err := checkRelPath(p); err != nil {
				return fmt.Errorf("stops %q: %w", p, err)
			}
			for _, o := range seen {
				if Within(p, o) || Within(o, p) {
					return fmt.Errorf("stops %q and %q overlap", o, p)
				}
			}
			seen = append(seen, p)
			// Un exclude peut être dans un dossier de stops (ex. paperless/export), pas l'inverse.
			for _, e := range c.Exclude {
				if Within(p, e) {
					return fmt.Errorf("stops %q is excluded by %q", p, e)
				}
			}
		}
	}
	if len(c.Stops) > 0 && orchestratorURL == "" {
		return errors.New("ORCHESTRATOR_URL is required when stops is set")
	}
	return nil
}

// checkSources vérifie la config face aux montages : chaque dossier de premier niveau a un
// emplacement d'hôte pour RESTORE.md, et chaque dossier de stops existe.
func checkSources(c *AppConfigFile) error {
	entries, err := os.ReadDir(c.BackupSrc)
	if err != nil {
		return err
	}
	for _, e := range entries {
		if _, ok := c.RestorePaths[e.Name()]; !ok {
			return fmt.Errorf("restorePaths: no host path for %q", e.Name())
		}
	}
	for _, s := range c.Stops {
		for _, p := range s.Paths {
			if _, err := os.Stat(filepath.Join(c.BackupSrc, p)); err != nil {
				return fmt.Errorf("stops %q: %w", p, err)
			}
		}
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

// HostPath donne l'emplacement sur l'hôte d'un chemin relatif à BackupSrc.
func (c *AppConfigFile) HostPath(rel string) string {
	top, sub, _ := strings.Cut(rel, "/")
	root, ok := c.RestorePaths[top]
	if !ok {
		root = filepath.Join(c.BackupSrc, top) // checkSources l'empêche au démarrage
	}
	if sub == "" {
		return root
	}
	return root + "/" + sub
}
