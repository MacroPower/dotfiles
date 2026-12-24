package usage

// maxRSSUnit is the number of bytes in one unit of ru_maxrss. macOS
// reports bytes.
const maxRSSUnit = 1

// selfPeakRSS returns the peak resident memory of this process in bytes.
// maxRSS is the peak that getrusage reports.
func selfPeakRSS(maxRSS int64) (int64, error) {
	return maxRSS, nil
}
