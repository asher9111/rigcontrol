package cli

import (
	"encoding/json"
	"fmt"
	"io"
	"strconv"
	"text/tabwriter"
	"time"
)

// timeLayout is how tables show times (local time).
const timeLayout = "2006-01-02 15:04"

// humanSize formats a byte count for tables, in powers of 1024 with Windows
// Explorer's labels (312 GB, 1.8 TB, 4.2 MB), as the viewer shows them: the
// same file reads the same size everywhere. JSON output carries raw bytes.
func humanSize(n uint64) string {
	const unit = 1024
	if n < unit {
		return strconv.FormatUint(n, 10) + " B"
	}
	units := []string{"KB", "MB", "GB", "TB", "PB", "EB"}
	v, i := float64(n)/unit, 0
	for v >= unit-0.05 && i < len(units)-1 {
		v /= unit
		i++
	}
	if v >= 100 {
		return fmt.Sprintf("%.0f %s", v, units[i])
	}
	return fmt.Sprintf("%.1f %s", v, units[i])
}

// localTime formats t in the local time zone for tables; "-" when unset.
func localTime(t time.Time) string {
	if t.IsZero() {
		return "-"
	}
	return t.Local().Format(timeLayout)
}

// printTable writes aligned columns. An empty table prints only the header.
func printTable(w io.Writer, headers []string, rows [][]string) {
	tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	row := func(cells []string) {
		for i, c := range cells {
			if i > 0 {
				io.WriteString(tw, "\t")
			}
			io.WriteString(tw, c)
		}
		io.WriteString(tw, "\n")
	}
	row(headers)
	for _, r := range rows {
		row(r)
	}
	tw.Flush()
}

// printJSON writes v as one indented JSON document. Callers pass non-nil
// slices so empty lists render as [].
func printJSON(w io.Writer, v any) error {
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	return enc.Encode(v)
}
