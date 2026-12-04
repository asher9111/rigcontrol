// Package disks lists the machine's volumes.
package disks

// Disk types.
const (
	TypeFixed     = "fixed"
	TypeRemovable = "removable"
	TypeNetwork   = "network"
	TypeCDROM     = "cdrom"
	TypeRAM       = "ram"
	TypeUnknown   = "unknown"
)

// Disk describes one volume. Transferable is true for fixed and removable
// disks, the ones worth pulling data from.
type Disk struct {
	Root         string `json:"root"`
	Label        string `json:"label"`
	Type         string `json:"type"`
	FS           string `json:"fs"`
	Free         uint64 `json:"free"`
	Total        uint64 `json:"total"`
	Transferable bool   `json:"transferable"`
}

func transferable(typ string) bool { return typ == TypeFixed || typ == TypeRemovable }
