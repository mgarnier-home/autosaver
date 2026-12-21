# Autosaver 2.0.0 — arrêt des stacks pendant la copie et RESTORE.md, spec de conception

Date : 21/12/2026.

## Objectif

Rendre restaurables les données des applis qui tiennent une base ouverte (Postgres d'Immich,
MariaDB de Paperless, SQLite de Vaultwarden, Home Assistant, Mealie…) et joindre à chaque
archive la procédure pour la restaurer.

Aujourd'hui, autosaver copie ces fichiers pendant que les bases écrivent : la copie peut être
incohérente. En 2.0.0, autosaver arrête la stack concernée (ou un seul de ses services) le temps
de copier son dossier, puis la relance. Une base arrêtée laisse des fichiers cohérents : aucun
export propre à une appli n'est nécessaire, et la restauration est la même partout (remettre le
dossier, relancer la stack).

**Critères de réussite :**

- chaque dossier déclaré dans `stops` est copié pendant que sa stack est arrêtée ;
- une stack arrêtée par autosaver est toujours relancée, même si la sauvegarde échoue ou si
  autosaver redémarre au milieu ;
- un arrêt ou une relance ratés se voient dans la notification ntfy et dans `/stats` ;
- l'archive contient un `RESTORE.md` qui suffit, avec la clé privée, à tout restaurer ;
- la coupure d'une stack dure le temps de copier son dossier, pas toute la sauvegarde.

## Hypothèses

- Les stacks sont pilotées par l'API d'orchestrator-cli (zephyr), qui gagne pour cela les actions
  `stop` et `start` et un statut de sortie fiable (voir « Dépendance : orchestrator-cli »).
- autosaver joint orchestrator-cli directement par Tailscale (`http://<IP de zephyr>:<port>`),
  jamais par Traefik : arrêter Authelia ou Traefik ne doit pas couper autosaver de l'API.
- La sauvegarde tourne la nuit ; une coupure de quelques minutes d'une stack est acceptée.
- Une stack arrêtée à la main avant la sauvegarde est relancée par elle (`compose start` ne sait
  pas qu'elle était arrêtée). Pour l'éviter, retirer son entrée de `stops`.

## Hors périmètre

- Exports propres aux applis (`pg_dumpall`, `document_exporter`…) : l'arrêt les rend inutiles.
  Les sauvegardes natives d'Immich (`immich/upload/backups`) restent copiées comme tout fichier.
- Passage du zip au tar (propriétaires et liens symboliques conservés) : le format d'archive ne
  change pas ; `RESTORE.md` donne les propriétaires à remettre.
- Copie non chiffrée de `RESTORE.md` à côté de l'archive.
- Test de restauration automatique.

## Configuration

Deux clés optionnelles s'ajoutent ; une config 1.3.0 reste valide et se comporte comme avant
(plus le `RESTORE.md`).

```yaml
backupSrc: /backups
fileName: backup-atlas.zip
keepDuration: 7
# Texte recopié tel quel dans RESTORE.md : où se trouve backupSrc sur l'hôte.
restorePath: ${ATLAS_DOCKER_DATA}
# Chemins relatifs à backupSrc, jamais copiés.
exclude:
  - ollama
# Dossiers copiés stack arrêtée, dans cet ordre, avant le reste.
stops:
  - path: immich/db
    host: athena
    stack: immich
    notes: Les originaux des photos sont sur le RAID d'atlas (/export/media), hors archive.
  - path: network/authelia
    host: apollon
    stack: network
    service: authelia     # n'arrête que ce service (Traefik reste en ligne)
remoteDest: { ... }       # inchangé
```

| Clé                 | Rôle                                                                        |
| ------------------- | --------------------------------------------------------------------------- |
| `restorePath`       | texte libre, affiché dans `RESTORE.md` ; défaut : `backupSrc`               |
| `exclude`           | dossiers ou fichiers ignorés ; listés dans `RESTORE.md` comme non sauvegardés |
| `stops[].path`      | dossier relatif à `backupSrc`                                               |
| `stops[].host`      | hôte de la stack, tel qu'orchestrator-cli le nomme                          |
| `stops[].stack`     | nom de la stack                                                             |
| `stops[].service`   | optionnel : n'arrêter que ce service de la stack                            |
| `stops[].notes`     | optionnel : texte ajouté à la section de ce dossier dans `RESTORE.md`       |

Variable d'environnement nouvelle : `ORCHESTRATOR_URL`, obligatoire dès que `stops` n'est pas
vide. Dans les compose de la stack `backup`, elle se compose de variables existantes :
`http://${ZEPHYR_IP}:${ZEPHYR_ORCHESTRATOR_PORT}`. Aucun nouveau secret.

**Validation au démarrage** (`log.Fatalf`, comme les autres erreurs de config) :

- chemins de `exclude` et de `stops` relatifs, propres (`filepath.Clean` identique, pas de `..`) ;
- deux chemins de `stops` ne sont pas imbriqués, et un chemin de `stops` n'est pas dans un
  `exclude` ; un `exclude` peut être dans un chemin de `stops` (ex. `paperless/export`) : il est
  sauté pendant la copie, et la commande `rsync` de `RESTORE.md` reçoit un `--exclude` pour ne
  pas l'effacer à la restauration ;
- `host` et `stack` non vides ; `stack` ne vaut ni `orchestrator` ni `backup` (arrêter l'API ou
  autosaver lui-même empêcherait la relance) ;
- `ORCHESTRATOR_URL` présent si `stops` n'est pas vide.

## Déroulement d'une sauvegarde

L'archive reste un seul zip chiffré envoyé en flux ; son arborescence est celle de la 1.3.0
(chemins relatifs à `backupSrc`), plus `RESTORE.md` à la racine.

1. Relancer les stacks restées dans `pendingStarts` (voir « Ne jamais laisser une stack
   arrêtée »).
2. Calculer la taille source : `backupSrc` moins les `exclude` (la progression en dépend).
3. Pour chaque entrée de `stops`, dans l'ordre :
   1. ajouter l'entrée à `pendingStarts` et enregistrer le fichier d'état ;
   2. `stop` ; en cas d'échec, noter l'alerte « copie à chaud » et continuer ;
   3. copier le dossier dans le zip ;
   4. `start`, même si la copie a échoué (dans un `defer`) ; jusqu'à 3 essais espacés de 30 s ;
      succès : retirer l'entrée de `pendingStarts` ; échec : la garder et envoyer l'alerte
      « stack arrêtée » (voir plus bas) ;
   5. si la copie a échoué, la sauvegarde s'arrête en erreur, comme aujourd'hui.
4. Copier le reste de `backupSrc`, en sautant les chemins de `stops` (déjà copiés) et ceux
   d'`exclude`.
5. Écrire `RESTORE.md`, dernière entrée du zip : il connaît alors les alertes, les tailles et les
   propriétaires relevés.

Pendant la copie d'un dossier de `stops`, autosaver relève le propriétaire (uid:gid) de sa racine
et compte les fichiers dont le propriétaire diffère : le zip ne conserve pas les propriétaires.

Une stack n'est donc arrêtée que pendant la copie de son dossier : quelques secondes pour
`immich/db` (400 Mo), environ une minute pour `paperless` (1,6 Go hors `export`).

## Ne jamais laisser une stack arrêtée

Avec `restart: unless-stopped`, un conteneur arrêté par `compose stop` ne repart pas seul, même
après un redémarrage de Docker. Protections :

- `pendingStarts` est écrit dans le fichier d'état (`<config>.stats.json`) **avant** l'appel à
  `stop`, et retiré après un `start` réussi ;
- au démarrage d'autosaver, après `stats.Open`, une goroutine relance chaque entrée de
  `pendingStarts` (mêmes 3 essais) ; il en est de même au début de chaque sauvegarde ;
- un `start` qui échoue après 3 essais envoie une notification ntfy séparée, titre
  « Stack <stack> (<host>) arrêtée », tag `rotating_light`, avec l'erreur et la commande à
  lancer à la main (`orchestrator-cli <stack> <host> start`).

## Dépendance : orchestrator-cli

Appel : `GET {ORCHESTRATOR_URL}/{command}/exec[?service=<service>]`, où `command` vaut
`<stack> <host> stop` ou `<stack> <host> start` (format existant `%s %s %s`, espaces encodés dans
l'URL). Délai maximal : 5 minutes par appel.

orchestrator-cli, dans sa version à venir, doit :

- offrir les actions `stop` (`docker compose stop`) et `start` (`docker compose start`), qui ne
  recréent pas les conteneurs et ne tirent pas d'image ;
- terminer chaque réponse de `/{command}/exec` par les trailers HTTP `X-Exit-Status` (`0` en
  cas de succès, `1` sinon) et `X-Exit-Error` (message d'une ligne) ;
- ne plus partager de contexte Docker entre deux commandes simultanées.

autosaver lit tout le corps de la réponse, puis le trailer. **Trailer absent ou différent de `0` =
échec** : une version d'orchestrator-cli qui ne le fournit pas fait échouer chaque `stop`, donc
copie à chaud et alerte, jamais d'arrêt sans relance vérifiable.

## Alertes, stats et notifications

- `Run` gagne un champ `warnings` (tableau de textes, absent si vide) dans `/stats` et le
  fichier d'état ; homepage l'ignore tant qu'il n'est pas mis à jour.
- Alertes possibles : « immich (athena) : arrêt impossible, copie à chaud : <erreur> »,
  « immich (athena) : relance impossible : <erreur> ».
- Une sauvegarde envoyée avec des alertes reste un succès (`success: true`) ; sa notification a
  pour titre « Sauvegarde <nom> réussie avec alertes », le tag `warning`, et liste les alertes.
- Le fichier d'état gagne `pendingStarts` (tableau d'entrées `{host, stack, service}`).

## RESTORE.md

Généré par autosaver, en français, sans aucune valeur de secret. Exemple pour atlas :

````markdown
# Restauration de backup-atlas

- Sauvegarde du 21/12/2026 02:00 (heure de Paris), autosaver 2.0.0.
- Source : `/backups` dans le conteneur, soit `${ATLAS_DOCKER_DATA}` sur l'hôte.
- 182 340 fichiers, 26,1 Go avant compression.

## 1. Déchiffrer et extraire

```sh
gpg --import autosaver-private.asc   # une fois par machine
gpg --output backup-atlas.zip --decrypt backup-atlas.zip.gpg
unzip backup-atlas.zip -d restore/
```

## 2. Reprendre les compose de cette date

Les dossiers de bases ne se relisent qu'avec la même version majeure de Postgres ou MariaDB que
celle de la sauvegarde :

```sh
git -C orchestrator checkout $(git -C orchestrator rev-list -1 --before="2026-12-21T01:00:00Z" main)
```

## 3. Dossiers copiés stack arrêtée

Pour chacun : arrêter la stack, remplacer le dossier, remettre le propriétaire, relancer.

### immich/db — stack immich (athena)

```sh
orchestrator-cli immich athena stop
rsync -a --delete restore/immich/db/ ${ATLAS_DOCKER_DATA}/immich/db/
sudo chown -R 1000:1000 ${ATLAS_DOCKER_DATA}/immich/db
orchestrator-cli immich athena start
```

Les originaux des photos sont sur le RAID d'atlas (/export/media), hors archive.

### network/authelia — service authelia de la stack network (apollon)

⚠️ Copie à chaud : l'arrêt a échoué (<erreur>). Les bases de ce dossier peuvent être
incohérentes.

…

## 4. Autres dossiers

Copiés sans arrêt de stack. Pour en restaurer un, arrêter la stack qui l'utilise, remplacer le
dossier avec `rsync -a --delete`, puis la relancer.

## Non sauvegardé

- `ollama`
````

Règles :

- la ligne `chown` donne le propriétaire relevé sur la racine du dossier ; si des fichiers en
  ont un autre, une ligne l'indique : « 12 fichiers ont un autre propriétaire, à vérifier » ;
- `service` présent : les commandes deviennent
  `orchestrator-cli <stack> <host> stop --service <service>` (option existante de la CLI) ;
- les dates sont en heure de Paris dans le texte et en UTC dans la commande `git` ;
- `restorePath` remplace `backupSrc` dans les commandes ; il est recopié tel quel (la variable
  n'est pas développée, aucune valeur de l'environnement n'entre dans le fichier).

## Configurations proposées (à valider au déploiement)

Les fichiers vivent dans `/mnt/docker-data/backup/autosaver/`.

**atlas** (`/mnt/docker-data`, toutes les applis dont les données sont sur atlas) :

| path                         | host    | stack      | service       |
| ---------------------------- | ------- | ---------- | ------------- |
| `immich/db`                  | athena  | immich     |               |
| `paperless`                  | athena  | paperless  |               |
| `bitwarden`                  | apollon | bitwarden  |               |
| `mealie`                     | athena  | mealie     |               |
| `domotique/home-assistant`   | athena  | domotique  | home-assistant |
| `domotique/frigate/config`   | athena  | domotique  | frigate       |
| `network/authelia`           | apollon | network    | authelia      |
| `utils/memos`                | apollon | utils      | memos         |
| `utils/pingvin`              | apollon | utils      | share         |
| `media/music`                | atlas   | media      | music         |
| `monitoring/grafana`         | atlas   | monitoring | grafana       |
| `monitoring/influxdb`        | atlas   | monitoring | influxdb      |
| `monitoring/openobserve`     | atlas   | monitoring | openobserve   |

Volontairement copiés sans arrêt : `network/adguard` (le DNS de zephyr ; seule `stats.db` est une
base, sans enjeu), `utils/visite` et `utils/trilium` (aucune stack ne les utilise).

**athena** (`/ssd-1/docker-data`) :

| path       | host   | stack | service  |
| ---------- | ------ | ----- | -------- |
| `jellyfin` | athena | media | jellyfin |

Exclusion proposée : `ollama` (13 Go de modèles retéléchargeables).

## Tests

Tests unitaires, avec un faux orchestrator-cli (`httptest.Server` qui renvoie ou non les
trailers) :

- validation de la config (chemins imbriqués, `..`, stack interdite, `ORCHESTRATOR_URL`
  manquant) ;
- chaque fichier apparaît une seule fois dans le zip ; les `exclude` n'y sont pas ; les dossiers
  de `stops` sont copiés entre leur `stop` et leur `start` ;
- `stop` en échec (statut `1` ou trailer absent) : copie à chaud, alerte, `start` tenté quand
  même ;
- `start` en échec : 3 essais, alerte, entrée gardée dans `pendingStarts` ;
- copie en échec dans un dossier de `stops` : `start` appelé, sauvegarde en erreur ;
- `pendingStarts` relu au démarrage et relancé ;
- `RESTORE.md` : contenu attendu pour une config donnée (fichier de référence), aucune valeur
  d'environnement développée.

## Vérification après déploiement

1. Déployer d'abord la version d'orchestrator-cli qui porte `stop` / `start`.
2. athena : `GET /run` à la main ; vérifier dans les logs l'arrêt puis la relance de jellyfin,
   l'état des conteneurs (`docker --context athena ps`), la notification et `/stats`.
3. atlas : même chose, puis vérifier que toutes les stacks de la table sont relancées.
4. Restauration réelle sur dev-vm-home : déchiffrer l'archive d'atlas, extraire `immich/db`,
   appliquer `chown` comme l'indique `RESTORE.md`, lancer l'image Postgres du compose sur ce
   dossier dans un conteneur jetable et vérifier qu'il démarre sans récupération et que
   `SELECT count(*) FROM asset` répond. Même chose pour `paperless/db` avec MariaDB.

## Mises à jour liées

- `README.md` : nouvelles clés, `ORCHESTRATOR_URL`, restauration renvoyant à `RESTORE.md`.
- orchestrator : `backup/*.backup.yml` (image 2.0.0, `ORCHESTRATOR_URL`) et les configs de
  `/mnt/docker-data/backup/autosaver/`, avec accord du propriétaire.
- homepage : affichage de `warnings` sur la carte Autosaver, plus tard et à part.
