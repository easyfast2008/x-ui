package model

// Receipts contain a client snapshot and hashes, never the proxy UUID.
type ClientOperation struct {
	Key         string `gorm:"primaryKey"`
	Subject     string
	Fingerprint string
	CreatedMS   int64 `gorm:"index"`
	Result      string
}
