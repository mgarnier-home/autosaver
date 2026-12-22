// Package restic lance le binaire restic sur un dépôt et lit sa sortie --json.
package restic

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"slices"
	"strconv"
	"strings"
)

// ErrIncomplete : le snapshot est créé, mais des fichiers n'ont pas pu être lus (code de sortie 3).
var ErrIncomplete = errors.New("snapshot created, but some files could not be read")

// Codes de sortie documentés de restic.
const (
	exitIncomplete    = 3
	exitRepoNotExists = 10
)

type Repo struct {
	Bin        string // "restic" s'il est vide
	Repository string
	Password   string
	Host       string   // --host des snapshots et de forget
	Options    []string // options globales, ex. -o sftp.args=…
}

// Summary est le message « summary » de restic backup --json.
type Summary struct {
	SnapshotID          string `json:"snapshot_id"`
	TotalFilesProcessed int64  `json:"total_files_processed"`
	TotalBytesProcessed int64  `json:"total_bytes_processed"`
	DataAddedPacked     int64  `json:"data_added_packed"`
}

type message struct {
	Type        string  `json:"message_type"`
	PercentDone float64 `json:"percent_done"`
	Summary
}

// Prepare crée le dépôt s'il n'existe pas, puis retire les verrous périmés d'une exécution
// interrompue. Seule l'absence de dépôt mène à init : on ne recrée jamais un dépôt illisible.
func (r *Repo) Prepare() error {
	err := r.run(nil, nil, "cat", "config")
	if exitCode(err) == exitRepoNotExists {
		err = r.run(nil, nil, "init")
	}
	if err != nil {
		return err
	}
	return r.run(nil, nil, "unlock")
}

// Backup sauvegarde paths (chemins absolus) en un snapshot. excludes sont des motifs restic.
func (r *Repo) Backup(paths, excludes, tags []string, progress func(percent float64)) (Summary, error) {
	args := r.backupArgs(tags)
	for _, e := range excludes {
		args = append(args, "--exclude", e)
	}
	return r.backup(nil, progress, append(args, paths...)...)
}

// BackupFile enregistre content comme un fichier /<name>, dans son propre snapshot.
func (r *Repo) BackupFile(name string, content []byte, tags []string) (Summary, error) {
	args := append(r.backupArgs(tags), "--stdin", "--stdin-filename", name)
	return r.backup(bytes.NewReader(content), nil, args...)
}

func (r *Repo) Forget(daily, monthly int) error {
	return r.run(nil, nil, "forget", "--host", r.Host,
		"--keep-daily", strconv.Itoa(daily), "--keep-monthly", strconv.Itoa(monthly))
}

func (r *Repo) Prune() error {
	return r.run(nil, nil, "prune")
}

// Check vérifie le dépôt et relit la fraction subset des données (ex. « 3/12 »).
func (r *Repo) Check(subset string) error {
	return r.run(nil, nil, "check", "--read-data-subset="+subset)
}

func (r *Repo) backupArgs(tags []string) []string {
	args := []string{"backup", "--json", "--host", r.Host}
	for _, t := range tags {
		args = append(args, "--tag", t)
	}
	return args
}

func (r *Repo) backup(stdin io.Reader, progress func(float64), args ...string) (Summary, error) {
	var sum Summary
	err := r.run(stdin, func(line []byte) {
		var m message
		if json.Unmarshal(line, &m) != nil {
			return
		}
		switch m.Type {
		case "status":
			if progress != nil {
				progress(m.PercentDone * 100)
			}
		case "summary":
			sum = m.Summary
		}
	}, args...)
	if exitCode(err) == exitIncomplete && sum.SnapshotID != "" {
		return sum, fmt.Errorf("%w: %v", ErrIncomplete, err)
	}
	return sum, err
}

// run lance restic ; onLine reçoit chaque ligne de stdout. L'erreur rendue reprend la fin de stderr.
func (r *Repo) run(stdin io.Reader, onLine func([]byte), args ...string) error {
	bin := r.Bin
	if bin == "" {
		bin = "restic"
	}
	cmd := exec.Command(bin, append(slices.Clone(r.Options), args...)...)
	// Le mot de passe passe par l'environnement, jamais par les arguments (visibles dans ps).
	cmd.Env = append(os.Environ(), "RESTIC_REPOSITORY="+r.Repository, "RESTIC_PASSWORD="+r.Password)
	cmd.Stdin = stdin
	var stderr tail
	cmd.Stderr = &stderr

	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return err
	}
	if err := cmd.Start(); err != nil {
		return err
	}
	scanner := bufio.NewScanner(stdout)
	scanner.Buffer(make([]byte, 64*1024), 4*1024*1024)
	for scanner.Scan() {
		if onLine != nil {
			onLine(scanner.Bytes())
		}
	}
	// Vider stdout même si une ligne dépasse le tampon : restic ne doit pas rester bloqué.
	_, _ = io.Copy(io.Discard, stdout)

	if err := cmd.Wait(); err != nil {
		return &Error{Args: args, Err: err, Stderr: stderr.String()}
	}
	return nil
}

// Error est l'échec d'une commande restic.
type Error struct {
	Args   []string
	Err    error
	Stderr string
}

func (e *Error) Error() string {
	msg := fmt.Sprintf("restic %s: %v", e.Args[0], e.Err)
	if e.Stderr != "" {
		msg += ": " + e.Stderr
	}
	return msg
}

func (e *Error) Unwrap() error { return e.Err }

func exitCode(err error) int {
	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) {
		return exitErr.ExitCode()
	}
	return -1
}

// tail garde les dernières lignes de stderr, de quoi expliquer une erreur sans tout recopier.
type tail struct{ lines []string }

const tailLines = 5

func (t *tail) Write(p []byte) (int, error) {
	for _, l := range strings.Split(strings.TrimRight(string(p), "\n"), "\n") {
		if l = strings.TrimSpace(l); l != "" {
			t.lines = append(t.lines, l)
		}
	}
	if len(t.lines) > tailLines {
		t.lines = t.lines[len(t.lines)-tailLines:]
	}
	return len(p), nil
}

func (t *tail) String() string { return strings.Join(t.lines, " | ") }
