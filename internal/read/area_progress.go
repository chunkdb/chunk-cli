package read

import "math/big"

func areaCheckpoint(check func() error) error {
	if check != nil {
		return check()
	}
	return nil
}

func (r areaPageRequest) boxRank(point [3]int64) *big.Int {
	rank := new(big.Int)
	for axis := range r.dims {
		width := new(big.Int).Sub(big.NewInt(r.last[axis]), big.NewInt(r.first[axis]))
		width.Add(width, big.NewInt(1))
		offset := new(big.Int).Sub(big.NewInt(point[axis]), big.NewInt(r.first[axis]))
		rank.Mul(rank, width).Add(rank, offset)
	}
	return rank
}

// boxProgress reports whether at most limit cells lie from start to end.
func (r areaPageRequest) boxProgress(start, end [3]int64, limit uint64) bool {
	before := new(big.Int).Sub(r.boxRank(end), r.boxRank(start))
	return before.Cmp(new(big.Int).SetUint64(limit)) < 0
}

func (r areaPageRequest) lastPoint() [3]int64 {
	var point [3]int64
	for axis := range r.dims {
		_, point[axis] = r.bounds(point, axis)
	}
	return point
}

// ballProgress is boxProgress for a ball. Each step admits a complete
// fastest-axis interval, never one cell at a time.
func (r areaPageRequest) ballProgress(point, end [3]int64, limit uint64, check func() error) (bool, error) {
	remaining := new(big.Int).SetUint64(limit)
	for {
		if err := areaCheckpoint(check); err != nil {
			return false, err
		}
		rowEnd := point
		_, rowEnd[r.dims-1] = r.bounds(point, r.dims-1)
		sameRow := true
		for axis := 0; axis < r.dims-1; axis++ {
			if point[axis] != end[axis] {
				sameRow = false
				break
			}
		}
		if sameRow {
			rowEnd[r.dims-1] = end[r.dims-1]
		}
		width := new(big.Int).Sub(big.NewInt(rowEnd[r.dims-1]), big.NewInt(point[r.dims-1]))
		width.Add(width, big.NewInt(1))
		if width.Sign() <= 0 || width.Cmp(remaining) > 0 {
			return false, nil
		}
		remaining.Sub(remaining, width)
		if rowEnd == end {
			return true, nil
		}
		next := r.nextPoint(rowEnd)
		if next == nil {
			return false, nil
		}
		point = *next
	}
}

// validProgressChecked reports whether a page of at most limit cells can end at
// cursor with cells left after it, or without a cursor at the end of the area.
func (r areaPageRequest) validProgressChecked(cursor *[3]int64, limit uint64, check func() error) (bool, error) {
	if err := areaCheckpoint(check); err != nil {
		return false, err
	}
	if cursor != nil && !r.contains(*cursor) {
		return false, nil
	}
	start := r.firstPoint()
	valid := cursor == nil
	var err error
	if start != nil {
		var end [3]int64
		if cursor == nil {
			end = r.lastPoint()
		} else if end = *cursor; CoordLess(end, *start, r.dims) || r.nextPoint(end) == nil {
			return false, nil
		}
		if r.around {
			valid, err = r.ballProgress(*start, end, limit, check)
		} else {
			valid = r.boxProgress(*start, end, limit)
		}
	}
	if err != nil {
		return false, err
	}
	if err := areaCheckpoint(check); err != nil {
		return false, err
	}
	return valid, nil
}
