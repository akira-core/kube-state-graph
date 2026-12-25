package api

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"flag"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/akira-core/kube-state-graph/pkg/kubegraph"
)

var recordBodyVersion = flag.Bool("record-body-version", false,
	"record the golden bodies as those of the current kubegraph.BodyVersion")

// bodyVersionRecord ties the golden bodies to the kubegraph.BodyVersion they
// belong to: one digest per golden, so that adding a golden and altering another
// in the same change are told apart.
//
// Digest covers all of them and sits on the line below the version on purpose.
// Two branches that each raise the version to the same number for different
// changes would otherwise merge without a conflict, and the second would ship
// under a version already in use.
type bodyVersionRecord struct {
	BodyVersion int               `json:"bodyVersion"`
	Digest      string            `json:"digest"`
	Goldens     map[string]string `json:"goldens"`
}

func newBodyVersionRecord(version int, goldens map[string]string) bodyVersionRecord {
	all := sha256.New()
	for _, name := range slices.Sorted(maps.Keys(goldens)) {
		fmt.Fprintf(all, "%s %s\n", name, goldens[name])
	}
	return bodyVersionRecord{BodyVersion: version, Digest: hex.EncodeToString(all.Sum(nil)), Goldens: goldens}
}

// TestGolden_BodyVersionCoversEveryGolden fails when a recorded golden body
// changed and kubegraph.BodyVersion did not. An embedder keys stored bodies by
// that version, so without the raise it would go on serving the old ones.
func TestGolden_BodyVersionCoversEveryGolden(t *testing.T) {
	require.NoError(t, checkBodyVersion(filepath.Join("testdata", "golden"), filepath.Join("testdata", "body-version.json"),
		kubegraph.BodyVersion, *recordBodyVersion))
}

// checkBodyVersion compares the goldens in dir with the ones recorded in file.
// With record it writes the current state to file, but never a changed golden
// under the version it was recorded with, and never a lower version.
func checkBodyVersion(dir, file string, version int, record bool) error {
	goldens, err := goldenDigests(dir)
	if err != nil {
		return err
	}
	got := newBodyVersionRecord(version, goldens)
	want, err := readBodyVersion(file)
	if err != nil {
		return err
	}
	if version < want.BodyVersion {
		return fmt.Errorf("kubegraph.BodyVersion went down from %d to %d: bodies stored under %d would be served again",
			want.BodyVersion, version, version)
	}
	if changed := changedGoldens(want.Goldens, goldens); len(changed) > 0 && version == want.BodyVersion {
		return fmt.Errorf("golden bodies changed under body version %d: %v\n"+
			"raise kubegraph.BodyVersion (pkg/kubegraph/cachekey.go), then record them with\n"+
			"go test ./internal/api -run Golden_BodyVersion -record-body-version", version, changed)
	}
	switch {
	case version == want.BodyVersion && got.Digest == want.Digest && maps.Equal(goldens, want.Goldens):
		return nil
	case !record:
		return fmt.Errorf("%s is out of date; record the current goldens with\n"+
			"go test ./internal/api -run Golden_BodyVersion -record-body-version", file)
	}
	return writeBodyVersion(file, got)
}

// changedGoldens names the recorded goldens whose body is not what it was. One
// that is gone counts when the change also adds a body nobody recorded: a
// scenario renamed and altered at once looks exactly like that.
func changedGoldens(want, got map[string]string) []string {
	recorded := slices.Collect(maps.Values(want))
	var gone, changed []string
	added := false
	for _, name := range slices.Sorted(maps.Keys(want)) {
		switch digest, ok := got[name]; {
		case !ok:
			gone = append(gone, name)
		case digest != want[name]:
			changed = append(changed, name)
		}
	}
	for name, digest := range got {
		if _, ok := want[name]; !ok && !slices.Contains(recorded, digest) {
			added = true
		}
	}
	if added {
		changed = append(changed, gone...)
	}
	return changed
}

func writeBodyVersion(file string, rec bodyVersionRecord) error {
	raw, err := json.MarshalIndent(rec, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(file, append(raw, '\n'), 0o644)
}

func goldenDigests(dir string) (map[string]string, error) {
	files, err := filepath.Glob(filepath.Join(dir, "*.json"))
	if err != nil {
		return nil, err
	}
	out := make(map[string]string, len(files))
	for _, file := range files {
		raw, err := os.ReadFile(file)
		if err != nil {
			return nil, err
		}
		sum := sha256.Sum256(raw)
		out[filepath.Base(file)] = hex.EncodeToString(sum[:])
	}
	return out, nil
}

// readBodyVersion reads the record. A lost one is an error and is never created
// anew: without it nobody can tell whether a golden changed.
func readBodyVersion(file string) (bodyVersionRecord, error) {
	raw, err := os.ReadFile(file)
	if err != nil {
		return bodyVersionRecord{}, fmt.Errorf("restore the record from git: %w", err)
	}
	var rec bodyVersionRecord
	if err := json.Unmarshal(raw, &rec); err != nil {
		return bodyVersionRecord{}, fmt.Errorf("restore the record from git: %s: %w", file, err)
	}
	if rec.BodyVersion < 1 || len(rec.Goldens) == 0 {
		return bodyVersionRecord{}, fmt.Errorf("restore the record from git: %s names no version or no golden", file)
	}
	return rec, nil
}

// Spec: "Changed golden body without a new version", on copies of the goldens.
func TestGolden_BodyVersionRules(t *testing.T) {
	const altered, removed, added = "single-cluster-cytoscape.json", "with-service-cytoscape.json", "brand-new-cytoscape.json"
	alter := func(t *testing.T, dir string) {
		t.Helper()
		require.NoError(t, os.WriteFile(filepath.Join(dir, altered), []byte("{}\n"), 0o600))
	}
	add := func(t *testing.T, dir string) {
		t.Helper()
		require.NoError(t, os.WriteFile(filepath.Join(dir, added), []byte("{}\n"), 0o600))
	}
	remove := func(t *testing.T, dir string) {
		t.Helper()
		require.NoError(t, os.Remove(filepath.Join(dir, removed)))
	}
	rename := func(t *testing.T, dir string) {
		t.Helper()
		require.NoError(t, os.Rename(filepath.Join(dir, removed), filepath.Join(dir, added)))
	}
	cases := map[string]struct {
		edit    []func(t *testing.T, dir string)
		version int
		// check and record are substrings of the error without and with the
		// flag; empty means no error.
		check, record string
	}{
		"nothing changed":                {version: 1},
		"changed under the same version": {edit: []func(*testing.T, string){alter}, version: 1, check: "raise kubegraph.BodyVersion", record: "raise kubegraph.BodyVersion"},
		"changed beside an added one":    {edit: []func(*testing.T, string){alter, add}, version: 1, check: "raise kubegraph.BodyVersion", record: "raise kubegraph.BodyVersion"},
		"changed under a new version":    {edit: []func(*testing.T, string){alter}, version: 2, check: "out of date"},
		"added only":                     {edit: []func(*testing.T, string){add}, version: 1, check: "out of date"},
		"removed only":                   {edit: []func(*testing.T, string){remove}, version: 1, check: "out of date"},
		"renamed only":                   {edit: []func(*testing.T, string){rename}, version: 1, check: "out of date"},
		"renamed and changed":            {edit: []func(*testing.T, string){remove, add}, version: 1, check: "raise kubegraph.BodyVersion", record: "raise kubegraph.BodyVersion"},
		"new version alone":              {version: 2, check: "out of date"},
		"version went down":              {version: 0, check: "went down", record: "went down"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			dir, file := t.TempDir(), filepath.Join(t.TempDir(), "body-version.json")
			require.NoError(t, os.CopyFS(dir, os.DirFS(filepath.Join("testdata", "golden"))))
			goldens, err := goldenDigests(dir)
			require.NoError(t, err)
			require.NoError(t, writeBodyVersion(file, newBodyVersionRecord(1, goldens)))
			before, err := os.ReadFile(file)
			require.NoError(t, err)
			for _, edit := range tc.edit {
				edit(t, dir)
			}

			check := checkBodyVersion(dir, file, tc.version, false)
			if tc.check == "" {
				require.NoError(t, check)
			} else {
				require.ErrorContains(t, check, tc.check)
			}
			after, err := os.ReadFile(file)
			require.NoError(t, err)
			assert.Equal(t, string(before), string(after), "checking never writes")

			record := checkBodyVersion(dir, file, tc.version, true)
			if tc.record != "" {
				require.ErrorContains(t, record, tc.record)
				return
			}
			require.NoError(t, record)
			require.NoError(t, checkBodyVersion(dir, file, tc.version, false), "the record is current")
		})
	}
}

// A lost record cannot be replaced by the flag, or deleting it would record any
// change under the current version.
func TestGolden_BodyVersionRecordIsRequired(t *testing.T) {
	dir := filepath.Join("testdata", "golden")
	for name, content := range map[string]string{"empty object": "{}", "conflict markers": "<<<<<<< HEAD\n", "missing": ""} {
		t.Run(name, func(t *testing.T) {
			file := filepath.Join(t.TempDir(), "body-version.json")
			if content != "" {
				require.NoError(t, os.WriteFile(file, []byte(content), 0o600))
			}
			for _, record := range []bool{false, true} {
				require.ErrorContains(t, checkBodyVersion(dir, file, 1, record), "restore the record from git")
			}
		})
	}
}
