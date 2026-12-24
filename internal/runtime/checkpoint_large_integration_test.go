package runtime

import (
	"agentflow/internal/checkpointpolicy"
	"crypto/rand"
	"crypto/sha256"
	"io"
	"os"
	"path/filepath"
	"testing"
)

// Explicit opt-in: uses several GiB of disk and substantial sequential I/O.
// Run with TMPDIR on a dedicated test filesystem, never on a production store.
func TestLargeCheckpointOptInRoundTrip(t *testing.T) {
	if os.Getenv("AGENTFLOW_TEST_LARGE_CHECKPOINT") != "1" {
		t.Skip("set AGENTFLOW_TEST_LARGE_CHECKPOINT=1 on a scratch filesystem")
	}
	t.Setenv("AGENTFLOW_CHECKPOINT_MAX_COMPRESSED_BYTES", "1073741824")
	t.Setenv("AGENTFLOW_CHECKPOINT_MAX_TAR_BYTES", "3221225472")
	t.Setenv("AGENTFLOW_CHECKPOINT_STORE_MAX_BYTES", "17179869184")
	for _, tc := range []struct {
		name   string
		size   int64
		random bool
	}{{"compressed-above-512MiB", 513 << 20, true}, {"expanded-above-2GiB", (2 << 30) + (1 << 20), false}} {
		t.Run(tc.name, func(t *testing.T) {
			base := t.TempDir()
			root := filepath.Join(base, "source")
			if err := os.Mkdir(root, 0700); err != nil {
				t.Fatal(err)
			}
			f, err := os.Create(filepath.Join(root, "payload"))
			if err != nil {
				t.Fatal(err)
			}
			if tc.random {
				_, err = io.CopyN(f, rand.Reader, tc.size)
			} else {
				err = f.Truncate(tc.size)
			}
			if err != nil {
				f.Close()
				t.Fatal(err)
			}
			if err = f.Close(); err != nil {
				t.Fatal(err)
			}
			archive, err := os.Create(filepath.Join(base, "snapshot.tar.gz"))
			if err != nil {
				t.Fatal(err)
			}
			defer archive.Close()
			if err = CreateWorkspaceCheckpointToContext(t.Context(), root, archive); err != nil {
				t.Fatal(err)
			}
			stat, err := archive.Stat()
			if err != nil {
				t.Fatal(err)
			}
			if tc.random && stat.Size() <= checkpointpolicy.LegacyArchive {
				t.Fatal("test did not exceed compressed legacy limit")
			}
			if _, err = archive.Seek(0, io.SeekStart); err != nil {
				t.Fatal(err)
			}
			if err = ValidateWorkspaceCheckpointFrom(archive); err != nil {
				t.Fatal(err)
			}
			if _, err = archive.Seek(0, io.SeekStart); err != nil {
				t.Fatal(err)
			}
			dest := filepath.Join(base, "restored")
			if err = RestoreWorkspaceCheckpointFrom(dest, archive); err != nil {
				t.Fatal(err)
			}
			digest := func(path string) [32]byte {
				file, e := os.Open(path)
				if e != nil {
					t.Fatal(e)
				}
				defer file.Close()
				h := sha256.New()
				n, e := io.Copy(h, file)
				if e != nil || n != tc.size {
					t.Fatal(n, e)
				}
				var out [32]byte
				copy(out[:], h.Sum(nil))
				return out
			}
			if digest(filepath.Join(root, "payload")) != digest(filepath.Join(dest, "payload")) {
				t.Fatal("restored content differs")
			}
			t.Logf("archive=%d bytes expanded payload=%d bytes", stat.Size(), tc.size)
		})
	}
}
