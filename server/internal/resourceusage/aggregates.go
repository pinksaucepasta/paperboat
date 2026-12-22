package resourceusage

import (
	"database/sql"
	"time"
)

// usageSum is one grouping set's row: over all time or one bucket, over all paths or one.
type usageSum struct {
	bucket            sql.NullTime
	mode, hosting     sql.NullString
	upload, download  sql.NullInt64
	allTime, allPaths sql.NullBool
}

// usageSums files the sums into the totals and the series. They come ordered, a group's own sum before its paths. Grouping
// sets keep combined totals and path breakdowns on the same filtered measurements and UTC bucket boundary.
type usageSums struct {
	out    *Result
	points map[time.Time]int
}

func (s usageSums) add(sum usageSum) {
	amount := Bytes{Upload: sum.upload.Int64, Download: sum.download.Int64}
	target := &s.out.Totals
	if !sum.allTime.Bool {
		start := sum.bucket.Time.UTC()
		index, ok := s.points[start]
		if !ok {
			index = len(s.out.Series)
			s.points[start] = index
			s.out.Series = append(s.out.Series, Point{Start: start, Totals: Totals{ByPath: []PathTotal{}}})
		}
		target = &s.out.Series[index].Totals
	}
	if sum.allPaths.Bool {
		target.Bytes = amount
		return
	}
	target.ByPath = append(target.ByPath, PathTotal{Mode: sum.mode.String, Hosting: sum.hosting.String, Bytes: amount})
}
