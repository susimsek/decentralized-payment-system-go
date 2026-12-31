package entity

type ChainCheckpoint struct {
	ChainID     uint64 `gorm:"primaryKey;autoIncrement:false"`
	BlockNumber uint64 `gorm:"not null"`
	BlockHash   string `gorm:"size:66;not null"`
	Revision    int64  `gorm:"not null"`
	Initialized bool   `gorm:"not null"`
	Frozen      bool   `gorm:"not null"`
}
