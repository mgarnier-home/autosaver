# autosaver

Service de sauvegarde : envoie chaque nuit un dossier dans un dépôt [restic](https://restic.net)
joint en SFTP. restic découpe les fichiers en blocs, ne transfère que les blocs nouveaux, et
chiffre tout avec le mot de passe du dépôt. Les dossiers qui contiennent des bases ouvertes sont
sauvegardés pendant que leur stack est arrêtée (par l'API d'orchestrator-cli), chacun dans son
propre snapshot, puis la stack est relancée. Rien n'est écrit sur le disque local.

Une sauvegarde se lance avec `GET /run` ; `GET /last` donne le résultat de la dernière exécution,
et `GET /stats` l'historique des 30 dernières (JSON, format décrit dans
`docs/superpowers/specs/2026-10-29-stats-design.md`). Depuis la 3.0.0, `sourceBytes` compte les
octets lus par restic et `archiveBytes` les octets réellement envoyés au dépôt. Depuis la 3.1.0,
chaque exécution liste ses `snapshots` (nom, identifiant, durée, octets lus et envoyés, fichiers,
durée de coupure de la stack, sauvegarde à chaud, erreur), et `progress` donne le snapshot en cours
(`label`), les octets traités sur le total et le temps restant estimé par restic. L'historique est
conservé dans `<config>.stats.json`, à côté du fichier de configuration.

## Configuration

Variables d'environnement :

- `CONFIG_FILE_PATH` : chemin du fichier YAML de configuration (défaut `./data/config.yaml`).
- `SERVER_PORT` : port HTTP (défaut `8080`).
- `RESTIC_PASSWORD` : mot de passe du dépôt (obligatoire). À conserver aussi hors du homelab :
  sans lui, le dépôt est illisible.
- `SSH_PRIVATE_KEY` : clé privée SFTP (obligatoire). Les `\n` littéraux d'une valeur sur une
  ligne sont acceptés.
- `NTFY_SERVER`, `NTFY_TOPIC` : notifications ntfy.
- `ORCHESTRATOR_URL` : API d'orchestrator-cli (5.2.0 ou plus), obligatoire si `stops` n'est pas
  vide. À joindre directement (`http://<IP de zephyr>:<port>`), pas par Traefik : arrêter Authelia
  ne doit pas couper autosaver de l'API.
- `ENV_FILE_PATH` : fichier `.env` chargé au démarrage (dev).

Fichier YAML :

```yaml
backupSrc: /backups                   # chemin absolu
host: atlas                           # nom des snapshots : ne pas changer
repository:
  sshHost: example.your-storagebox.de
  sshPort: 23
  sshUser: user
  path: restic/atlas                  # relatif au dossier de connexion
retention:                            # valeurs par défaut
  daily: 7
  monthly: 12
restorePaths:                         # emplacement sur l'hôte de chaque dossier de backupSrc,
  docker-data: ${ATLAS_DOCKER_DATA}   # recopié tel quel dans RESTORE.md
  immich-originaux: /export/media/immich-originaux
exclude:                              # relatifs à backupSrc, jamais sauvegardés
  - docker-data/ollama
  - docker-data/paperless/export
stops:                                # sauvegardés stack arrêtée, dans cet ordre, avant le reste
  - paths: [docker-data/immich/db]
    host: athena
    stack: immich
    notes: Les originaux sont dans immich-originaux.
  - paths: [docker-data/network/authelia]
    host: apollon
    stack: network
    service: authelia                 # optionnel : n'arrêter que ce service
```

restic garde son cache (index, arbres des snapshots) dans `/root/.cache`. Y monter un volume local,
propre à chaque hôte et hors de `backupSrc`, évite de tout retélécharger après une recréation du
conteneur.

Au démarrage, chaque dossier de premier niveau de `backupSrc` doit avoir une entrée dans
`restorePaths`, et chaque chemin de `stops` doit exister.

## Déroulement

1. Relance des stacks restées arrêtées par une sauvegarde interrompue.
2. Création du dépôt s'il n'existe pas, retrait des verrous périmés. Un dépôt injoignable arrête
   la sauvegarde avant tout arrêt de stack.
3. Pour chaque entrée de `stops` : arrêt, snapshot de ses `paths`, relance.
4. Snapshot du reste de `backupSrc`, sans arrêt.
5. Snapshot de `RESTORE.md` (étiquette `restore-doc`).
6. `restic forget` selon `retention`. Le dimanche, `restic prune` puis `restic check` sur un
   douzième des données (un autre chaque semaine).

Tous les snapshots d'une nuit portent l'étiquette `run-<AAAA-MM-JJ-HHMM>`. Un snapshot raté
n'arrête pas les suivants ; la sauvegarde finit alors en échec. Des fichiers illisibles donnent un
snapshot incomplet et une alerte.

Une stack arrêtée est relancée même si le snapshot échoue (3 essais). Si la relance échoue, elle
est notée dans `pendingStarts` du fichier d'état, relancée au démarrage suivant d'autosaver et au
début de la sauvegarde suivante, et une alerte ntfy donne la commande à lancer. Un arrêt raté ne
bloque pas la sauvegarde : le dossier est sauvegardé à chaud et la sauvegarde est notée « réussie
avec alertes » (champ `warnings` de `/stats`). Les stacks `orchestrator` et `backup` ne peuvent
pas être arrêtées.

Une stack arrêtée à la main avant la sauvegarde est relancée par elle. Un `service` absent de la
stack n'arrête rien et ne produit pas d'erreur : vérifier les noms après chaque changement.

La rétention s'applique par groupe d'hôte et de chemins. Une entrée retirée de `stops` garde ses
derniers snapshots ; pour les supprimer (vérifier d'abord avec `--dry-run`) :

```sh
restic forget --prune $(restic snapshots --host atlas --path /backups/<chemin> --json | jq -r '.[].short_id')
```

## Restauration

Depuis n'importe quelle machine, avec restic 0.17 ou plus récent, l'accès SFTP à la storage box et
le mot de passe du dépôt :

```sh
export RESTIC_REPOSITORY=sftp://user@example.your-storagebox.de:23/restic/atlas
export RESTIC_PASSWORD=…
restic dump latest --tag restore-doc /RESTORE.md
```

Chaque `RESTORE.md` donne, pour chaque snapshot de sa nuit, la commande exacte qui le restaure à
sa place sur l'hôte, entre l'arrêt et la relance de la stack concernée. restic restaure aussi
propriétaires et droits quand il tourne en root.

Les archives zip d'avant la 3.0.0 (dossier `./backups` de la storage box) restent en place et se
déchiffrent avec la clé privée PGP :

```sh
gpg --import autosaver-private.asc   # une fois par machine
gpg --output backup-atlas.zip --decrypt backup-atlas.zip.gpg
```

## Développement

```sh
task start      # build + lancement avec /mnt/dev/autosaver/.env
task test       # le test d'intégration du paquet restic demande restic dans le PATH
```

Les tests tournent sur chaque PR vers `main`. L'image `mgarnier11/autosaver` est publiée en
poussant un tag `vX.Y.Z` sur un commit de `main` (image taguée `X.Y.Z` et `latest`).
