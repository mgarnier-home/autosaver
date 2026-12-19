package config

import (
	"errors"
	"log"
	"path/filepath"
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

	AppConfig *AppConfigFile
}

func getAppEnvConfig() (appEnvConfig *AppEnvConfig) {
	common.InitEnvFromFile()

	appEnvConfig = &AppEnvConfig{
		ServerPort:     common.GetEnv("SERVER_PORT", 8080),
		ConfigFilePath: common.GetEnv("CONFIG_FILE_PATH", "./data/config.yaml"),
		SSHPrivateKey:  common.GetEnv("SSH_PRIVATE_KEY", ""),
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
