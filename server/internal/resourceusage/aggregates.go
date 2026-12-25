package resourceusage

import (
	"encoding/json"
	"time"
)

// addSums takes the totals and the series of detailQuery, before its page of resources: both come from the same filtered rows
// and UTC buckets.
func addSums(raw []byte, out *Result) error {
	var sums []struct {
		Bucket           time.Time
		Mode, Hosting    string
		Upload, Download int64
		AllTime          int `json:"all_time"`
		AllPaths         int `json:"all_paths"`
	}
	if err := json.Unmarshal(raw, &sums); err != nil {
		return err
	}
	out.Totals.ByPath = []PathTotal{}
	indexes := map[time.Time]int{}
	for _, s := range sums {
		amount := Bytes{Upload: s.Upload, Download: s.Download}
		target := &out.Totals
		if s.AllTime == 0 {
			start := s.Bucket.UTC()
			index, ok := indexes[start]
			if !ok {
				index = len(out.Series)
				indexes[start] = index
				out.Series = append(out.Series, Point{Start: start, Totals: Totals{ByPath: []PathTotal{}}})
			}
			target = &out.Series[index].Totals
		}
		if s.AllPaths != 0 {
			target.Bytes = amount
			continue
		}
		target.ByPath = append(target.ByPath, PathTotal{Mode: s.Mode, Hosting: s.Hosting, Bytes: amount})
	}
	return nil
}
