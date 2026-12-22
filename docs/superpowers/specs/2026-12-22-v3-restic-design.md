# Autosaver 3.0.0 — sauvegardes restic, spec de conception

Date : 22/12/2026.

## Objectif

Remplacer l'archive zip chiffrée envoyée chaque nuit par des **snapshots restic**, et étendre la
sauvegarde d'atlas aux données qui manquent aujourd'hui pour reconstruire le homelab.

En 2.0.0, chaque nuit renvoie l'archive complète (19 Go pour atlas), et chaque jour conservé
occupe autant de place sur la storage box. Restic découpe les fichiers en blocs et n'envoie que
les blocs nouveaux : une nuit ordinaire envoie quelques centaines de Mo, et l'historique coûte peu
de place. C'est ce qui rend possible d'ajouter les originaux d'Immich (39 Go) et les repos de dev.

Ce qui ne change pas : autosaver garde la main sur l'arrêt et la relance des stacks (2.0.0), les
notifications ntfy, `/run`, `/last` et `/stats`.

**Critères de réussite :**

- atlas sauvegarde `docker-data`, les originaux d'Immich, les données de seaweedfs (bucket des
  secrets) et les repos personnels de dev ; athena sauvegarde son `docker-data` ;
- chaque dossier de `stops` est sauvegardé pendant que sa stack est arrêtée, et la coupure dure le
  temps de **son** snapshot, pas toute la sauvegarde ;
- une stack arrêtée par autosaver est toujours relancée (comportement de la 2.0.0 conservé) ;
- un snapshot raté n'empêche pas les autres ; il fait échouer la sauvegarde et se voit dans ntfy
  et `/stats` ;
- l'historique suit la même politique qu'aujourd'hui : 7 jours, puis un par mois pendant un an ;
- le dépôt est vérifié chaque semaine, en relisant une partie des données ;
- `RESTORE.md`, stocké dans le dépôt, donne pour chaque snapshot de la nuit la commande exacte
  qui le restaure.

## Décisions prises

| Sujet | Décision |
| --- | --- |
| Outil | restic, appelé par autosaver (binaire dans l'image). Backrest n'est pas utilisé. |
| Dépôts | un par hôte : `restic/atlas` et `restic/athena` sur la storage box |
| Arrêt des stacks | une par une, comme en 2.0.0 : un snapshot par entrée de `stops` |
| Contenu ajouté | originaux d'Immich, données seaweedfs, repos personnels de dev |
| Non ajouté | films, séries, animés, drone, musique, `atrier`, enregistrements de Frigate |
| Anciennes archives zip | laissées telles quelles dans `./backups` ; autosaver n'y touche plus |

## Hypothèses

- La storage box reste la seule destination, jointe en SFTP sur le port 23 avec la clé SSH
  actuelle (`SSH_PRIVATE_KEY`).
- Un mot de passe de dépôt unique, `RESTIC_PASSWORD`, chiffre les deux dépôts. Il remplace la
  paire de clés PGP pour les nouvelles sauvegardes. Il doit être conservé **hors du homelab**
  (sur papier ou dans un gestionnaire extérieur) : Vaultwarden fait partie de la sauvegarde, il ne
  peut pas garder la clé qui la déchiffre.
- La première sauvegarde d'atlas envoie environ 70 Go ; sa durée dépend du débit montant d'atlas.
  Les dossiers de `stops` pèsent environ 11 Go au total : lors de ce premier envoi, la coupure de
  Paperless ou de Home Assistant peut durer plusieurs minutes. Les nuits suivantes, elle revient à
  quelques secondes.
- Les dépôts tiennent sur la storage box : 545 Go libres au 21/12/2026, les anciennes archives
  zip restant en place.

## Hors périmètre

- **Backrest** ou toute interface web : restic suffit en ligne de commande. Backrest pourra plus
  tard ouvrir les dépôts sans changement de format.
- **Suppression ou migration des anciennes archives zip** : décision reportée. La 3.0.0 ne les
  supprime plus (la rotation de `./backups` disparaît avec le code SFTP) : les 7 dernières
  archives quotidiennes et celles du 1er de chaque mois restent en place jusqu'à décision.
- Sauvegarde des configurations système (openmediavault, `/etc/pve` de cronos) et des anciens
  disques de cronos.
- Une seconde destination (règle du 3-2-1) : un autre dépôt restic pourra être ajouté plus tard.

## Montages

Les sources sont montées en lecture seule sous `/backups`, chacune dans son dossier, pour que les
chemins des snapshots disent d'où viennent les fichiers.

atlas (`orchestrator/backup/atlas.backup.yml`) :

| Montage | Source sur atlas | Taille |
| --- | --- | --- |
| `/backups/docker-data` | volume `docker-data` | 27 Go |
| `/backups/immich-originaux` | volume `media_media`, sous-dossier `immich-originaux` | 39 Go |
| `/backups/s3` | volume `s3` (données de seaweedfs) | 1 Mo |
| `/backups/dev` | `/export/dev/home` (nouveau volume local en bind) | 4,4 Go avant exclusions |

athena : `/backups/docker-data` (volume `docker-data-local`, 3,8 Go hors modèles d'ollama).

`/export/dev/work` n'est pas sauvegardé.

## Configuration

`fileName`, `keepDuration`, `localDest` et `remoteDest.sshPath` disparaissent, ainsi que la
variable `PGP_PUBLIC_KEY`. Exemple pour atlas :

```yaml
backupSrc: /backups
# Nom donné aux snapshots (--host) : ne pas changer, la rétention se fait par hôte.
host: atlas
repository:
  sshHost: <storage box>
  sshPort: 23
  sshUser: <utilisateur>
  path: restic/atlas
retention:
  daily: 7
  monthly: 12
# Emplacement sur l'hôte de chaque dossier de backupSrc, recopié tel quel dans RESTORE.md.
restorePaths:
  docker-data: ${ATLAS_DOCKER_DATA}
  immich-originaux: /export/media/immich-originaux
  s3: /export/s3
  dev: /export/dev/home
# Chemins relatifs à backupSrc, jamais sauvegardés.
exclude:
  - docker-data/immich/upload/thumbs   # exemple, à décider au déploiement
# Noms exclus à toute profondeur : dépendances et caches régénérables.
excludeNames:
  - node_modules
  - .angular
  - .venv
  - __pycache__
  - .terraform
stops:
  - paths: [docker-data/immich/db]
    host: athena
    stack: immich
  - paths: [docker-data/seaweedfs, s3]
    host: atlas
    stack: storage
    notes: orchestrator-cli ne lit le bucket qu'à son démarrage ; le couper quelques secondes est sans effet.
  # … les entrées de la 2.0.0, préfixées par docker-data/
```

**Changements par rapport à la 2.0.0 :**

- `stops[].path` devient `paths` (une liste) : une stack peut avoir des données dans plusieurs
  montages, comme seaweedfs (`docker-data/seaweedfs` et `s3`), et ses dossiers doivent être pris
  pendant le même arrêt.
- `restorePath` devient `restorePaths`, un chemin d'hôte par dossier de premier niveau de
  `backupSrc`. Un dossier de premier niveau sans entrée est refusé à la validation.
- `excludeNames` est nouveau ; `exclude` garde son sens (chemins ancrés).

**Validation au démarrage** (en plus de celle de la 2.0.0) : `host`, `repository` et
`RESTIC_PASSWORD` obligatoires ; `retention.daily` et `retention.monthly` positifs ; chaque
chemin de `paths` existe et n'en chevauche aucun autre ; `excludeNames` ne contient pas de `/`.
La liste des stacks interdites reste `orchestrator` et `backup` : `storage` est autorisée.

## Accès au dépôt

- L'image embarque `restic` (copié de l'image officielle, version épinglée par digest) et
  `openssh-client` : le backend SFTP de restic appelle `ssh`.
- Au démarrage, autosaver écrit `SSH_PRIVATE_KEY` dans un fichier en `0600` hors de `/config`, et
  un `~/.ssh/config` pour l'hôte de la storage box : port, utilisateur, clé, et
  `UserKnownHostsFile /config/known_hosts` avec `StrictHostKeyChecking accept-new`. La clé d'hôte
  est ainsi enregistrée au premier contact et vérifiée ensuite.
- `RESTIC_PASSWORD` est passé à restic par l'environnement, jamais en argument.
- Si le dépôt n'existe pas (`restic cat config` répond que le dépôt est absent), autosaver le crée
  avec `restic init`. Toute autre erreur fait échouer la sauvegarde : on ne réinitialise jamais un
  dépôt qu'on n'a pas su lire.

## Déroulement d'une sauvegarde

1. Relancer les stacks restées dans `pendingStarts` (2.0.0, inchangé).
2. `restic unlock` : retire les verrous laissés par une sauvegarde interrompue (restic ne retire
   que les verrous périmés).
3. Pour chaque entrée de `stops`, dans l'ordre : arrêt de la stack, `restic backup` de ses
   `paths`, relance. Si l'arrêt échoue, le snapshot est pris à chaud et une alerte est notée,
   comme en 2.0.0.
4. `restic backup /backups` pour tout le reste, en excluant les chemins de `stops`, `exclude` et
   `excludeNames`. Pas d'arrêt.
5. `RESTORE.md` est sauvegardé dans son propre snapshot (`restic backup --stdin
   --stdin-filename RESTORE.md --tag restore-doc`), en dernier, pour pouvoir citer les identifiants
   de tous les snapshots de la nuit.
6. `restic forget --host <host> --keep-daily 7 --keep-monthly 12` : marque les snapshots à
   supprimer, sans réécrire le dépôt.
7. Le dimanche seulement : `restic prune`, puis `restic check --read-data-subset=n/12`, où `n`
   tourne chaque semaine (numéro de semaine modulo 12, plus 1). Toutes les données sont ainsi
   relues en douze semaines, environ 6 Go par semaine pour atlas.

Chaque `restic backup` porte `--host <host>`, l'étiquette `run-<date et heure de début>`, et
`stop` ou `reste`. L'identifiant renvoyé par `--json` (`snapshot_id` du message `summary`) est
gardé pour `RESTORE.md`.

**Échecs.** Un snapshot raté (étapes 3 et 4) est noté et la sauvegarde continue avec les
suivants : elle finit en échec, avec la liste des snapshots manqués. Un échec aux étapes 6 ou 7
fait aussi échouer la sauvegarde : les snapshots de la nuit, eux, sont bien dans le dépôt. Un
échec de `check` est notifié à part (titre « Dépôt restic de <host> à vérifier »), car il signale
des données abîmées dans la sauvegarde elle-même.

**Rétention et dossiers retirés.** restic applique la rétention par groupe d'hôte et de chemins.
Un dossier retiré de `stops` forme un groupe qui ne reçoit plus de snapshots : ses derniers
snapshots restent jusqu'à un `restic forget` manuel, indiqué dans le README.

## Ne jamais laisser une stack arrêtée

Inchangé par rapport à la 2.0.0 : `pendingStarts` dans le fichier de stats, trois tentatives de
relance espacées de 30 s, relance au démarrage d'autosaver et au début de chaque sauvegarde,
alerte ntfy avec la commande `orchestrator-cli` à lancer à la main.

## Stats et notifications

`/stats` garde ses champs ; deux changent de sens :

- `sourceBytes` : octets lus par restic (`total_bytes_processed`, additionnés sur les snapshots) ;
- `archiveBytes` : octets réellement envoyés, après déduplication et compression
  (`data_added_packed`).

`steps` reçoit les étapes `stops`, `backup`, `restoreDoc`, `forget` et, le dimanche, `prune` et
`check`. La progression de l'étape en cours vient des messages `status` de `restic backup --json`
(`percent_done`), snapshot par snapshot.

La notification de fin donne la durée, les octets lus et envoyés, le nombre de snapshots et les
alertes, comme aujourd'hui.

## RESTORE.md

Généré à chaque nuit, il ne cite que des identifiants de snapshots de cette nuit. Exemple pour
atlas :

````markdown
# Restauration d'atlas — nuit du 22/12/2026 (autosaver 3.0.0)

## 0. Accès au dépôt

    export RESTIC_REPOSITORY=sftp:<utilisateur>@<storage box>:restic/atlas
    export RESTIC_PASSWORD=…        # conservé hors du homelab
    restic snapshots --tag run-2026-12-22T02:30

Ce fichier lui-même : `restic dump latest --tag restore-doc RESTORE.md`.

## 1. Reprendre les compose de cette date

    git -C orchestrator checkout $(git -C orchestrator rev-list -1 --before="2026-12-22T01:30:00Z" main)

## 2. Dossiers sauvegardés stack arrêtée

### docker-data/immich/db — stack immich (athena)

    orchestrator-cli immich athena stop
    restic restore 1a2b3c4d:/backups/docker-data/immich/db --target ${ATLAS_DOCKER_DATA}/immich/db --delete
    orchestrator-cli immich athena start

## 3. Le reste

    restic restore 9f8e7d6c:/backups/docker-data --target ${ATLAS_DOCKER_DATA}
    restic restore 9f8e7d6c:/backups/immich-originaux --target /export/media/immich-originaux
    …

## Non sauvegardé

(exclusions de la config, films, séries, musique, enregistrements de Frigate…)
````

restic restaure propriétaires, droits et liens symboliques : l'étape `chown` de la 2.0.0
disparaît. La syntaxe `snapshot:sous-dossier` et l'option `--delete` demandent restic 0.17 ou
plus récent, ce que `RESTORE.md` rappelle.

La première étape d'une reconstruction complète, avant tout `RESTORE.md`, est décrite dans le
README : installer restic, donner l'accès à la storage box, retrouver le mot de passe, puis lire
`RESTORE.md` avec `restic dump`.

## Code

- **Supprimé :** `backup/archive.go` (zip, PGP), `external/copy.go` (SFTP), la rotation des
  dossiers de `./backups`, la dépendance `gopenpgp` et la bibliothèque SFTP si plus rien ne s'en sert.
- **Nouveau :** `restic/` : construit les commandes, les lance avec `os/exec` et
  `RESTIC_PASSWORD` dans l'environnement, et lit la sortie `--json`.
- **Conservé :** `backup/stops.go` (arrêt et relance), `stats/`, `server/`, les notifications.
  `copyStopped` devient l'appel à restic pour les `paths` de l'entrée.
- La sauvegarde reçoit l'exécuteur restic comme elle reçoit déjà `stackAction` : les tests
  utilisent un faux.

## Tests

- Unitaires, avec un faux restic : ordre arrêt → backup → relance pour chaque entrée ; un backup
  raté laisse la suite tourner et relance quand même la stack ; snapshot à chaud si l'arrêt
  échoue ; `prune` et `check` seulement le dimanche, avec la bonne fraction ; exclusions
  transmises ; `RESTORE.md` cite les bons identifiants et chemins d'hôte.
- Validation : `paths` qui se chevauchent, dossier de premier niveau sans `restorePaths`,
  `excludeNames` avec `/`, `RESTIC_PASSWORD` absent.
- Intégration, avec le vrai binaire restic sur un dépôt local (dossier temporaire) : sauvegarde
  d'une arborescence, restauration avec `snapshot:sous-dossier`, comparaison des contenus et des
  propriétaires. La CI installe la même version de restic que l'image ; le test est sauté si
  restic est absent en local.

## Vérification après déploiement

1. athena d'abord (petit volume) : `/run` à la main, puis `restic snapshots` et `restic check`
   depuis le conteneur.
2. Restauration d'un dossier dans un dossier temporaire (par exemple `docker-data/jellyfin`) et
   comparaison avec l'original (`diff -r`, propriétaires).
3. atlas : premier `/run` lancé à la main à une heure choisie (premier envoi long), puis suivi de la
   durée de coupure de chaque stack dans les logs.
4. Le lendemain : taille envoyée d'une nuit ordinaire dans `/stats`, et un dimanche, le passage de
   `prune` et `check`.

## Mises à jour liées

- **orchestrator** : `atlas.backup.yml` et `athena.backup.yml` (montages, `RESTIC_PASSWORD`,
  retrait de `PGP_PUBLIC_KEY`, image 3.0.0).
- **Secrets** : nouvelle variable `RESTIC_PASSWORD`, à créer avec l'accord du propriétaire.
- **Configs** `config-atlas.yml` et `config-athena.yml` : nouveau format, entrée `storage`.
- **homepage** : le widget autosaver affiche `archiveBytes` ; vérifier que le libellé
  (« archive ») reste juste pour « données envoyées ».
- **README** : nouvelle configuration, reconstruction depuis zéro, `forget` manuel d'un groupe
  retiré.
- Les anciennes archives zip et la clé privée PGP restent nécessaires pour restaurer une date
  antérieure à la 3.0.0.
