package repocontext

const (
	SchemaVersion = 1

	defaultMaxWalkEntries = 50000
	defaultMaxFiles       = 20000
	defaultMaxFileBytes   = 1 << 20
	defaultMaxScanBytes   = 64 << 20
	defaultMaxTerms       = 32
	defaultMaxResults     = 24
	defaultMaxSeeds       = 32
	defaultMaxExcerpt     = 16 << 10
	defaultMaxQueryBytes  = 64 << 10
)

// Limits are upper bounds. Zero uses the default, while larger values are
// clamped to the default so a caller cannot make repository scanning unbounded.
type Limits struct {
	MaxWalkEntries  int
	MaxFiles        int
	MaxFileBytes    int64
	MaxScanBytes    int64
	MaxTerms        int
	MaxResults      int
	MaxSeeds        int
	MaxExcerptBytes int
	MaxQueryBytes   int64
}

type Options struct {
	SeedFiles []string
	Query     string
	Limits    Limits
}

type Stats struct {
	WalkEntries        int   `json:"walk_entries"`
	FilesRead          int   `json:"files_read"`
	BytesScanned       int64 `json:"bytes_scanned"`
	IgnoredDirectories int   `json:"ignored_directories"`
	SymlinksSkipped    int   `json:"symlinks_skipped"`
	BinariesSkipped    int   `json:"binaries_skipped"`
}

type Result struct {
	Path             string   `json:"path"`
	Kind             string   `json:"kind"`
	Reason           string   `json:"reason"`
	MatchedTerms     []string `json:"matched_terms"`
	HitLines         []int    `json:"hit_lines"`
	ContentSHA256    string   `json:"content_sha256"`
	ExcerptSHA256    string   `json:"excerpt_sha256"`
	EvidenceRef      string   `json:"evidence_ref"`
	Truncated        bool     `json:"truncated"`
	ExcerptTruncated bool     `json:"excerpt_truncated"`
	excerpt          []byte
}

type Manifest struct {
	SchemaVersion int      `json:"schema_version"`
	QueryTerms    []string `json:"query_terms"`
	Seeds         []string `json:"seeds"`
	Results       []Result `json:"results"`
	Warnings      []string `json:"warnings"`
	Stats         Stats    `json:"stats"`
	EvidenceRefs  []string `json:"evidence_refs"`
}

func effectiveLimits(input Limits) Limits {
	return Limits{
		MaxWalkEntries:  clampInt(input.MaxWalkEntries, defaultMaxWalkEntries),
		MaxFiles:        clampInt(input.MaxFiles, defaultMaxFiles),
		MaxFileBytes:    clampInt64(input.MaxFileBytes, defaultMaxFileBytes),
		MaxScanBytes:    clampInt64(input.MaxScanBytes, defaultMaxScanBytes),
		MaxTerms:        clampInt(input.MaxTerms, defaultMaxTerms),
		MaxResults:      clampInt(input.MaxResults, defaultMaxResults),
		MaxSeeds:        clampInt(input.MaxSeeds, defaultMaxSeeds),
		MaxExcerptBytes: clampInt(input.MaxExcerptBytes, defaultMaxExcerpt),
		MaxQueryBytes:   clampInt64(input.MaxQueryBytes, defaultMaxQueryBytes),
	}
}

func clampInt(value, upper int) int {
	if value <= 0 || value > upper {
		return upper
	}
	return value
}

func clampInt64(value, upper int64) int64 {
	if value <= 0 || value > upper {
		return upper
	}
	return value
}
