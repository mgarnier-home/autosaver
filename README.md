# autosaver

Service de sauvegarde : zippe et chiffre un dossier à la volée vers un hôte distant en SFTP. Rien
n'est écrit sur le disque local : la sauvegarde ne demande pas d'espace libre. L'archive est
envoyée sous le nom `<fichier>.gpg.part`, renommée à la fin, et supprimée en cas d'échec. Une sauvegarde se lance avec `GET /run` ; `GET /last` donne le résultat de la
dernière exécution, et `GET /stats` l'historique des 30 dernières (JSON, format décrit dans
`docs/superpowers/specs/2026-10-29-stats-design.md`). Cet historique est conservé dans
`<config>.stats.json`, à côté du fichier de configuration.

## Configuration

Variables d'environnement :

- `CONFIG_FILE_PATH` : chemin du fichier YAML de configuration (défaut `./data/config.yaml`).
- `SERVER_PORT` : port HTTP (défaut `8080`).
- `SSH_PRIVATE_KEY` : clé privée pour la copie SFTP.
- `PGP_PUBLIC_KEY` : clé publique OpenPGP armurée qui chiffre les archives (obligatoire ; une clé
  privée est refusée). Les `\n` littéraux d'une valeur sur une ligne sont acceptés.
- `NTFY_SERVER`, `NTFY_TOPIC` : notifications ntfy.
- `ENV_FILE_PATH` : fichier `.env` chargé au démarrage (dev).

## Restauration

Avec la clé privée correspondante (hors du homelab) :

```sh
gpg --import autosaver-private.asc   # une fois par machine
gpg --output backup-atlas.zip --decrypt backup-atlas.zip.gpg
unzip backup-atlas.zip -d restore/
```

Les archives d'avant la 1.3.0 se déchiffrent avec la même commande `gpg --decrypt` et le mot de
passe reçu par mail.

## Développement

```sh
task start      # build + lancement avec /mnt/dev/autosaver/.env
task test
```

Les tests tournent sur chaque PR vers `main`. L'image `mgarnier11/go-autosaver` est publiée en
poussant un tag `vX.Y.Z` sur un commit de `main` (image taguée `X.Y.Z` et `latest`).
