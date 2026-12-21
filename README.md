# autosaver

Service de sauvegarde : zippe et chiffre un dossier à la volée vers un hôte distant en SFTP. Les
dossiers qui contiennent des bases ouvertes sont copiés pendant que leur stack est arrêtée (par
l'API d'orchestrator-cli), puis la stack est relancée. Rien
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
- `ORCHESTRATOR_URL` : API d'orchestrator-cli (5.2.0 ou plus), obligatoire si `stops` n'est pas
  vide. À joindre directement (`http://<IP de zephyr>:<port>`), pas par Traefik : arrêter Authelia
  ne doit pas couper autosaver de l'API.
- `ENV_FILE_PATH` : fichier `.env` chargé au démarrage (dev).

Fichier YAML :

```yaml
backupSrc: /backups
fileName: backup-atlas.zip
keepDuration: 7                       # jours ; le 1er du mois est gardé un an
restorePath: ${ATLAS_DOCKER_DATA}     # recopié tel quel dans RESTORE.md
exclude:                              # relatifs à backupSrc, jamais copiés
  - ollama
  - paperless/export
stops:                                # copiés stack arrêtée, dans cet ordre, avant le reste
  - path: immich/db
    host: athena
    stack: immich
    notes: Les originaux sont sur le RAID d'atlas, hors archive.
  - path: network/authelia
    host: apollon
    stack: network
    service: authelia                 # optionnel : n'arrêter que ce service
remoteDest:
  sshHost: example.your-storagebox.de
  sshPort: 23
  sshUser: user
  sshPath: ./backups
```

Une stack arrêtée est relancée même si la copie échoue (3 essais). Si la relance échoue, elle est
notée dans `pendingStarts` du fichier d'état, relancée au démarrage suivant d'autosaver et au
début de la sauvegarde suivante, et une alerte ntfy donne la commande à lancer. Un arrêt raté ne
bloque pas la sauvegarde : le dossier est copié à chaud et la sauvegarde est notée « réussie avec
alertes » (champ `warnings` de `/stats`). Les stacks `orchestrator` et `backup` ne peuvent pas
être arrêtées.

Une stack arrêtée à la main avant la sauvegarde est relancée par elle. Un `service` absent de la
stack n'arrête rien et ne produit pas d'erreur : vérifier les noms après chaque changement.

## Restauration

Chaque archive contient à sa racine un `RESTORE.md` : date, commandes pour déchiffrer, version
des compose à reprendre, et pour chaque dossier de `stops` les commandes d'arrêt, de copie, de
`chown` et de relance.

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
