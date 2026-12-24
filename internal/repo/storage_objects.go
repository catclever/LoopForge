package repo

import "time"

// storageObjectRow is metadata only. Payloads live in the configured storage
// directory; this row deliberately contains no blob column.
type storageObjectRow struct {
	ID                 string `gorm:"primaryKey;size:64"`
	StoreID            string `gorm:"size:64;index"`
	Kind               string `gorm:"size:32;index"`
	FormatVersion      int    `gorm:"not null;default:1"`
	Codec              string `gorm:"size:16"`
	SHA256             string `gorm:"size:64;index"`
	CompressedBytes    int64
	LogicalBytes       int64
	EntryCount         int64
	State              string `gorm:"size:24;index"`
	CreatedAt          time.Time
	VerifiedAt         *time.Time
	RetiredAt          *time.Time
	DeleteAfter        *time.Time `gorm:"index"`
	DeletionGeneration int64      `gorm:"not null;default:0"`
	Error              string     `gorm:"type:text"`
}

func (storageObjectRow) TableName() string { return "run_storage_objects" }

type storageJobRow struct {
	ID              string `gorm:"primaryKey;size:64"`
	Kind            string `gorm:"size:32;index"`
	OwnerType       string `gorm:"size:32;index"`
	OwnerID         string `gorm:"size:128;index"`
	ObjectID        string `gorm:"size:64;index"`
	Phase           string `gorm:"size:32;index"`
	LeaseToken      string `gorm:"size:64"`
	LeaseOwner      string `gorm:"size:128"`
	LeaseUntil      *time.Time
	SourceArchiveID string `gorm:"size:64"`
	SourceSHA256    string `gorm:"size:64"`
	SourceBytes     int64
	SourceChunks    int
	BytesDone       int64
	Attempts        int
	RetryAt         *time.Time
	RetainUntil     *time.Time
	Error           string `gorm:"type:text"`
	CreatedAt       time.Time
	UpdatedAt       time.Time
}

func (storageJobRow) TableName() string { return "run_storage_jobs" }
