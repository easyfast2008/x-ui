package model

// Receipts contain a client snapshot and hashes, never the proxy UUID.
type ClientOperation struct {
	Key         string `gorm:"primaryKey"`
	Subject     string `gorm:"index"`
	Fingerprint string
	CreatedMS   int64 `gorm:"index"`
	Result      string
}

type InboundBackup struct {
	ID        int `gorm:"primaryKey"`
	InboundID int
	Owner     int
	CreatedMS int64 `gorm:"index"`
	Payload   string
}
