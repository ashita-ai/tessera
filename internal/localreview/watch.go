package localreview

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/ashita-ai/tessera/internal/discovery"
)

const (
	WatchFilename = "tessera-watches.json"
	maxWatchBytes = 512 << 10
)

type WatchFile struct {
	Version int              `json:"version"`
	Watches []OperationWatch `json:"watches"`
}

type OperationWatch struct {
	Service               string `json:"service"`
	Operation             string `json:"operation"`
	Mode                  string `json:"mode"`
	Destination           string `json:"destination"`
	SpecPath              string `json:"spec_path,omitempty"`
	RegistrationFile      string `json:"registration_file,omitempty"`
	registrationOperation string
	registrationAdded     bool
	ambiguousWire         bool
}

type WatchResult struct {
	possibleMove   *discovery.RouteMove
	candidateReads []discovery.NewResponseRead
	omittedReads   int
	Signal         string         `json:"signal"`
	Watch          OperationWatch `json:"watch"`
	Status         string         `json:"status"`
	Reasons        []string       `json:"reasons"`
	Callers        []string       `json:"callers"`
}

type WatchNotification struct {
	Destination string `json:"destination"`
	Text        string `json:"text"`
	Delivered   bool   `json:"delivered,omitempty"`
}

type WatchPreview struct {
	BaseCommit    string              `json:"base_commit"`
	HeadCommit    string              `json:"head_commit,omitempty"`
	Results       []WatchResult       `json:"results"`
	Notifications []WatchNotification `json:"notifications"`
}

var watchDestination = regexp.MustCompile(`^[a-z][a-z0-9-]{0,31}$`)

func watchLabel(s string, size int) bool {
	return s != "" && len(s) <= size && strings.TrimSpace(s) == s && strings.IndexFunc(s, unicode.IsControl) < 0 && !strings.Contains(s, "://") && !strings.Contains(s, "\\")
}

func watchPath(s string) bool {
	return watchLabel(s, 1024) && fs.ValidPath(s) && s != "." && !strings.ContainsAny(s, "\\:?#")
}

func decodeWatches(input io.Reader) ([]OperationWatch, error) {
	data, err := io.ReadAll(io.LimitReader(input, maxWatchBytes+1))
	if err != nil || len(data) > maxWatchBytes || !utf8.Valid(data) {
		return nil, errors.New("expected a UTF-8 watch file up to 512 KiB")
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	var file WatchFile
	if decoder.Decode(&file) != nil || decoder.Decode(new(any)) != io.EOF || file.Version != 1 || len(file.Watches) < 1 || len(file.Watches) > 100 {
		return nil, errors.New("expected a version 1 watch file with 1 to 100 watches and no unknown fields")
	}
	return validateWatches(file.Watches)
}

func validateWatches(rules []OperationWatch) ([]OperationWatch, error) {
	seen := make(map[[4]string]bool)
	for i, w := range rules {
		if !watchLabel(w.Service, 200) || !watchLabel(w.Operation, 500) || strings.ContainsAny(w.Operation, "*?#") ||
			!watchDestination.MatchString(w.Destination) {
			return nil, fmt.Errorf("watch %d needs an exact service, operation and lowercase destination name", i+1)
		}
		if (w.Mode != "any" && w.Mode != "breaking" && w.Mode != "source") || (w.Mode == "source" && w.RegistrationFile == "") {
			return nil, fmt.Errorf("watch %d needs mode any, breaking or source (requires registration_file)", i+1)
		}
		if (w.SpecPath == "" && w.RegistrationFile == "") || (w.SpecPath != "" && !watchPath(w.SpecPath)) || (w.RegistrationFile != "" && !watchPath(w.RegistrationFile)) {
			return nil, fmt.Errorf("watch %d needs a repository-relative spec_path or registration_file", i+1)
		}
		key := [4]string{w.Service, w.Operation, w.SpecPath, w.Destination}
		if seen[key] {
			return nil, fmt.Errorf("watch %d repeats an operation and destination", i+1)
		}
		seen[key] = true
	}
	return rules, nil
}

func ReadWatchFile(ctx context.Context, dir, filename, commit string) ([]OperationWatch, error) {
	if !watchPath(filename) {
		return nil, errors.New("--file must be relative to the project directory")
	}
	if commit != "" {
		// Notification destinations must come from the trusted baseline.
		// Read the Git object itself, without following worktree symlinks.
		cmd := reviewGitCommand(ctx, dir, "cat-file", "blob", commit+":./"+filename)
		out, err := cmd.StdoutPipe()
		if err != nil || cmd.Start() != nil {
			return nil, errors.New("cannot read the baseline watch file")
		}
		rules, err := decodeWatches(out)
		out.Close()
		if cmd.Wait() != nil {
			return nil, errors.New("could not read the watch file from the baseline commit")
		}
		return rules, err
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	info, err := fs.Lstat(root.FS(), filename)
	if err != nil || !info.Mode().IsRegular() {
		return nil, errors.New("expected a regular local watch file. Export it from the contract catalog or use --file")
	}
	f, err := root.Open(filename)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	return decodeWatches(f)
}
