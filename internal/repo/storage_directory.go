package repo

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

var ErrExternalStorageRequired = errors.New("external storage is not configured; initialize a persistent directory and set AGENTFLOW_STORAGE_ROOT (SQL payload writes are disabled)")

type storageStoreRow struct {
	ID             string `gorm:"primaryKey;size:16"`
	StoreID        string `gorm:"size:64;not null"`
	InstallationID string `gorm:"size:64;not null"`
}

func (storageStoreRow) TableName() string { return "run_storage_stores" }

type storageMarker struct {
	Version        int    `json:"version"`
	StoreID        string `json:"storeId"`
	InstallationID string `json:"installationId"`
}

func storageID(prefix string) (string, error) {
	b := make([]byte, 24)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return prefix + hex.EncodeToString(b), nil
}

// canonicalStoragePath also resolves symlinked parents of paths that have not
// been created yet. No startup directory creation or permission repair occurs.
func canonicalStoragePath(path string) (string, error) {
	if !filepath.IsAbs(path) {
		return "", fmt.Errorf("storage and workspace paths must be absolute")
	}
	path = filepath.Clean(path)
	resolved, err := filepath.EvalSymlinks(path)
	if err == nil {
		return resolved, nil
	}
	if !errors.Is(err, os.ErrNotExist) {
		return "", err
	}
	parent := filepath.Dir(path)
	if parent == path {
		return "", err
	}
	resolved, err = canonicalStoragePath(parent)
	if err != nil {
		return "", err
	}
	return filepath.Join(resolved, filepath.Base(path)), nil
}

func storageDirectoryPath(dir, workspace string) (string, error) {
	dir = strings.TrimSpace(dir)
	resolved, err := canonicalStoragePath(dir)
	if err != nil {
		return "", err
	}
	if resolved == filepath.Dir(resolved) {
		return "", fmt.Errorf("storage root cannot be a filesystem root")
	}
	if strings.TrimSpace(workspace) != "" {
		ws, err := canonicalStoragePath(workspace)
		if err != nil {
			return "", err
		}
		for _, pair := range [][2]string{{ws, resolved}, {resolved, ws}} {
			rel, err := filepath.Rel(pair[0], pair[1])
			if err != nil {
				return "", err
			}
			if rel == "." || filepath.IsLocal(rel) {
				return "", fmt.Errorf("storage root and workspace root must not contain each other")
			}
		}
	}
	return resolved, nil
}

func readStorageMarker(root *os.Root) (storageMarker, error) {
	var marker storageMarker
	info, err := root.Lstat("store.json")
	if err != nil {
		return marker, err
	}
	if !storageRegularFile(info) || info.Size() > 4096 || info.Mode().Perm()&0077 != 0 {
		return marker, fmt.Errorf("invalid storage marker")
	}
	f, err := root.Open("store.json")
	if err != nil {
		return marker, err
	}
	defer f.Close()
	opened, err := f.Stat()
	if err != nil || !os.SameFile(info, opened) {
		return marker, fmt.Errorf("storage marker changed while opening")
	}
	body, err := io.ReadAll(io.LimitReader(f, 4097))
	if err != nil {
		return marker, err
	}
	if err := json.Unmarshal(body, &marker); err != nil {
		return marker, err
	}
	if marker.Version != 1 || !isStoredFileID(marker.StoreID, "store-") || !isStoredFileID(marker.InstallationID, "installation-") {
		return marker, fmt.Errorf("invalid storage identity")
	}
	return marker, nil
}

// InitializeWorkspaceCheckpointDirectory is explicit administration, never a
// startup repair. It creates an identity and binds it to this database once.
// Repeating it with the same directory is safe; another DB/store pair is refused.
func (r *RunsRepo) InitializeWorkspaceCheckpointDirectory(dir, workspace string) error {
	path, err := storageDirectoryPath(dir, workspace)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(path, 0700); err != nil {
		return err
	}
	root, err := os.OpenRoot(path)
	if err != nil {
		return err
	}
	defer root.Close()
	info, err := os.Stat(path)
	if err != nil {
		return err
	}
	if info.Mode().Perm()&0077 != 0 {
		return fmt.Errorf("storage directory must have private permissions (0700)")
	}

	marker, err := readStorageMarker(root)
	if errors.Is(err, os.ErrNotExist) {
		var count int64
		if err := r.DB.Model(&storageStoreRow{}).Count(&count).Error; err != nil {
			return err
		}
		if count != 0 {
			return fmt.Errorf("registered storage marker is missing; restore the original mount/marker")
		}
		entries, err := os.ReadDir(path)
		if err != nil {
			return err
		}
		if len(entries) != 0 {
			return fmt.Errorf("initialize storage only in an empty directory")
		}
		marker.Version = 1
		if marker.StoreID, err = storageID("store-"); err != nil {
			return err
		}
		if marker.InstallationID, err = storageID("installation-"); err != nil {
			return err
		}
		data, err := json.Marshal(marker)
		if err != nil {
			return err
		}
		f, err := root.OpenFile("store.json", os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
		if err != nil {
			return err
		}
		_, writeErr := f.Write(data)
		syncErr := f.Sync()
		closeErr := f.Close()
		if err := errors.Join(writeErr, syncErr, closeErr); err != nil {
			return err
		}
		if err := syncStorageDirectory(root); err != nil {
			return err
		}
	} else if err != nil {
		return err
	}
	// Explicit registration is additive, not a startup upsert that could replace
	// another installation's identity. A unique singleton serializes contenders.
	row := storageStoreRow{ID: "primary", StoreID: marker.StoreID, InstallationID: marker.InstallationID}
	if err := r.DB.Clauses(clause.OnConflict{DoNothing: true}).Create(&row).Error; err != nil {
		return err
	}
	return r.ConfigureWorkspaceCheckpointDirectory(path, workspace)
}

// ConfigureWorkspaceCheckpointDirectory only opens an initialized store. Missing
// configuration keeps legacy reads available but never enables SQL writes.
func (r *RunsRepo) ConfigureWorkspaceCheckpointDirectory(dir, workspace string) error {
	if strings.TrimSpace(dir) == "" {
		return ErrExternalStorageRequired
	}
	path, err := storageDirectoryPath(dir, workspace)
	if err != nil {
		return err
	}
	root, err := os.OpenRoot(path)
	if err != nil {
		return err
	}
	defer root.Close()
	info, err := os.Stat(path)
	if err != nil {
		return err
	}
	if info.Mode().Perm()&0077 != 0 {
		return fmt.Errorf("storage directory must have private permissions (0700)")
	}

	marker, err := readStorageMarker(root)
	if err != nil {
		return err
	}
	var row storageStoreRow
	if err := r.DB.Where("id = ?", "primary").Take(&row).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return fmt.Errorf("storage is not registered; run explicit storage initialization")
		}
		return err
	}
	if row.StoreID != marker.StoreID || row.InstallationID != marker.InstallationID {
		return fmt.Errorf("storage identity does not match database")
	}
	r.checkpointDir, r.checkpointStoreID, r.checkpointInstallationID = path, marker.StoreID, marker.InstallationID
	return nil
}

func (r *RunsRepo) openStorageRoot() (*os.Root, error) {
	if r.checkpointDir == "" {
		return nil, ErrExternalStorageRequired
	}
	root, err := os.OpenRoot(r.checkpointDir)
	if err != nil {
		return nil, err
	}
	marker, err := readStorageMarker(root)
	if err != nil || marker.StoreID != r.checkpointStoreID || marker.InstallationID != r.checkpointInstallationID {
		root.Close()
		if err != nil {
			return nil, err
		}
		return nil, fmt.Errorf("storage identity changed; refusing this mount")
	}
	return root, nil
}

// ExternalCheckpointStorage reports whether the configured checkpoint target
// is still the registered, identity-checked file store. It deliberately opens
// and validates the marker on every decision so a removed or replaced mount
// falls back to the legacy SQL contract.
func (r *RunsRepo) ExternalCheckpointStorage() bool {
	root, err := r.openStorageRoot()
	if err != nil {
		return false
	}
	return root.Close() == nil
}

func syncStorageDirectory(root *os.Root) error {
	f, err := root.Open(".")
	if err != nil {
		return err
	}
	defer f.Close()
	return f.Sync()
}
