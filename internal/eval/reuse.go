package eval

import (
	"bufio"
	"cmp"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

const (
	fullHashLimit   = 64 << 20 // files up to 64 MiB are hashed in full
	sampleChunkSize = 1 << 20  // larger checkpoints hash size plus head, middle and tail 1 MiB windows
)

type serveKeySpec struct {
	Schema         string   `json:"schema"`
	Box            string   `json:"box"`
	GoinferRev     string   `json:"goinfer_rev"`
	GoinferServe   string   `json:"goinfer_serve"`
	Model          string   `json:"model"`
	Args           []string `json:"args"`
	Ctx            []int    `json:"ctx"`
	DecodePath     string   `json:"decode_path"`
	ExpectFallback string   `json:"expect_fallback,omitempty"`
}

type cellKeySpec struct {
	Schema        string `json:"schema"`
	ServeKey      string `json:"serve_key"`
	TackRev       string `json:"tack_rev"`
	ProbeThinking bool   `json:"probe_thinking,omitempty"`
}

// armKeys returns the full E0 arm identity (cellKey) and the deterministic goinfer-serve admission/check identity
// (serveKey). serveKey intentionally excludes TackRev and ProbeThinking so non-timed fit probes and goinfer-serve check
// results remain reusable when tack changes without altering the server binary, checkpoint or load flags.
func armKeys(m *Manifest, arm Arm, tackRev string, digests map[string]string) (cellKey, serveKey string) {
	decodePath := arm.DecodePath
	if decodePath == "" {
		decodePath = DecodePathFor(arm.Args)
	}
	ctxs := arm.Ctx
	if len(ctxs) == 0 {
		ctxs = []int{16384, 8192}
	}
	sSpec := serveKeySpec{
		Schema:         "e0-serve/v1",
		Box:            m.Box,
		GoinferRev:     m.GoinferRev,
		GoinferServe:   cachedDigest(m.GoinferServe, digests),
		Model:          cachedDigest(arm.ModelPath, digests),
		Args:           slices.Clone(arm.Args),
		Ctx:            slices.Clone(ctxs),
		DecodePath:     decodePath,
		ExpectFallback: arm.ExpectFallback,
	}
	serveKey = structHashHex(sSpec)
	cSpec := cellKeySpec{
		Schema:        "e0-cell/v1",
		ServeKey:      serveKey,
		TackRev:       tackRev,
		ProbeThinking: arm.ProbeThinking,
	}
	return structHashHex(cSpec), serveKey
}

func structHashHex(v any) string {
	b, _ := json.Marshal(v)
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:12])
}

func cachedDigest(path string, cache map[string]string) string {
	if path == "" {
		return ""
	}
	clean := filepath.Clean(path)
	if cache != nil {
		if d, ok := cache[clean]; ok {
			return d
		}
	}
	d := pathContentDigest(clean, 0)
	if cache != nil {
		cache[clean] = d
	}
	return d
}

func pathContentDigest(clean string, depth int) string {
	fi, err := os.Stat(clean)
	if err != nil {
		return "missing:" + clean
	}
	if fi.IsDir() {
		if depth > 2 {
			return "dir:" + filepath.Base(clean)
		}
		entries, err := os.ReadDir(clean)
		if err != nil {
			return "dir-unreadable:" + clean
		}
		h := sha256.New()
		for _, e := range entries {
			if strings.HasPrefix(e.Name(), ".") {
				continue
			}
			fmt.Fprintf(h, "%s=%s\n", e.Name(), pathContentDigest(filepath.Join(clean, e.Name()), depth+1))
		}
		return "dir:" + hex.EncodeToString(h.Sum(nil)[:16])
	}
	f, err := os.Open(clean)
	if err != nil {
		return fmt.Sprintf("stat:%d", fi.Size())
	}
	defer f.Close()
	size := fi.Size()
	h := sha256.New()
	if size <= fullHashLimit {
		if _, err := io.Copy(h, f); err != nil {
			return fmt.Sprintf("stat:%d", size)
		}
		return "sha256:" + hex.EncodeToString(h.Sum(nil))
	}
	var sz [8]byte
	binary.LittleEndian.PutUint64(sz[:], uint64(size))
	h.Write(sz[:])
	buf := make([]byte, sampleChunkSize)
	for _, off := range []int64{0, size/2 - sampleChunkSize/2, size - sampleChunkSize} {
		n, _ := f.ReadAt(buf, max(0, off))
		h.Write(buf[:n])
	}
	return "sampled:" + hex.EncodeToString(h.Sum(nil))
}

type storedVerdict struct {
	Arm         string
	CellKey     string
	ServeKey    string
	Verdict     string
	Why         string
	Window      int
	AdmittedCtx int
	Reasons     []string
}

type storedFit struct {
	ServeKey       string
	Ctx            int
	Admitted       bool
	FitLine        string
	DecodePath     string
	WantDecodePath string
	ContextWindow  int
}

type storedCheck struct {
	ServeKey   string
	Exit       int
	FailedRows int
	Output     []byte
	HasOutput  bool
}

type reuseStore struct {
	verdictsByArmCell map[string]storedVerdict // "<arm>\x00<cell_key>" -> latest verdict in Out/results.jsonl
	fitsByServeKey    map[string]storedFit     // serve_key -> latest admitted fit record
	verdictsByServe   map[string]storedVerdict // serve_key -> latest non-void verdict
	checksByServeKey  map[string]storedCheck   // serve_key -> latest completed check (exit >= 0)
}

func newReuseStore() *reuseStore {
	return &reuseStore{
		verdictsByArmCell: make(map[string]storedVerdict),
		fitsByServeKey:    make(map[string]storedFit),
		verdictsByServe:   make(map[string]storedVerdict),
		checksByServeKey:  make(map[string]storedCheck),
	}
}

func (s *reuseStore) loadFile(path string, sameOut bool, strict bool) error {
	f, err := os.Open(path)
	if err != nil {
		if os.IsNotExist(err) && !strict {
			return nil
		}
		return err
	}
	defer f.Close()
	baseDir := filepath.Dir(path)
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 1<<20), 1<<26)
	lineNo := 0
	for sc.Scan() {
		lineNo++
		text := strings.TrimSpace(sc.Text())
		if text == "" {
			continue
		}
		var rec struct {
			Arm            string   `json:"arm"`
			Phase          string   `json:"phase"`
			CellKey        string   `json:"cell_key"`
			ServeKey       string   `json:"serve_key"`
			Verdict        string   `json:"verdict"`
			Why            string   `json:"why"`
			Window         int      `json:"window"`
			AdmittedCtx    int      `json:"admitted_ctx"`
			Reasons        []string `json:"reasons"`
			Void           []string `json:"void"`
			Ctx            int      `json:"ctx"`
			Admitted       bool     `json:"admitted"`
			FitLine        string   `json:"fit_line"`
			DecodePath     string   `json:"decode_path"`
			WantDecodePath string   `json:"want_decode_path"`
			ContextWindow  int      `json:"context_window"`
			Exit           *int     `json:"exit"`
			FailedRows     int      `json:"failed_rows"`
			Output         string   `json:"output"`
		}
		if err := json.Unmarshal(sc.Bytes(), &rec); err != nil {
			if strict {
				return fmt.Errorf("%s:%d: %w", path, lineNo, err)
			}
			continue
		}
		switch rec.Phase {
		case "fit":
			if rec.ServeKey != "" && rec.Admitted {
				s.fitsByServeKey[rec.ServeKey] = storedFit{
					ServeKey:       rec.ServeKey,
					Ctx:            rec.Ctx,
					Admitted:       true,
					FitLine:        rec.FitLine,
					DecodePath:     rec.DecodePath,
					WantDecodePath: rec.WantDecodePath,
					ContextWindow:  rec.ContextWindow,
				}
			}
		case "check":
			if rec.ServeKey != "" && rec.Exit != nil && *rec.Exit >= 0 {
				chk := storedCheck{
					ServeKey:   rec.ServeKey,
					Exit:       *rec.Exit,
					FailedRows: rec.FailedRows,
				}
				outPath := cmp.Or(rec.Output, filepath.Join(baseDir, "check-"+rec.Arm+".txt"))
				if b, err := os.ReadFile(outPath); err == nil {
					chk.Output = b
					chk.HasOutput = true
				} else if b, err := os.ReadFile(filepath.Join(baseDir, "check-"+rec.Arm+".txt")); err == nil {
					chk.Output = b
					chk.HasOutput = true
				}
				s.checksByServeKey[rec.ServeKey] = chk
			}
		case "verdict":
			reasons := rec.Reasons
			if len(reasons) == 0 {
				reasons = rec.Void
			}
			sv := storedVerdict{
				Arm:         rec.Arm,
				CellKey:     rec.CellKey,
				ServeKey:    rec.ServeKey,
				Verdict:     rec.Verdict,
				Why:         rec.Why,
				Window:      rec.Window,
				AdmittedCtx: rec.AdmittedCtx,
				Reasons:     reasons,
			}
			if sameOut && rec.Arm != "" && rec.CellKey != "" {
				s.verdictsByArmCell[rec.Arm+"\x00"+rec.CellKey] = sv
			}
			if rec.ServeKey != "" && sv.isMeasured() {
				s.verdictsByServe[rec.ServeKey] = sv
			}
		}
	}
	return sc.Err()
}

func (v storedVerdict) isMeasured() bool {
	return v.Verdict != "" && v.Verdict != "void" && v.Verdict != "unexpected" && len(v.Reasons) == 0
}

// reusableForRun reports whether v satisfies a full arm skip under Resume. A fit-only verdict ("admitted") satisfies
// only a fit-only run; any completed measured verdict (eligible, parked, fail or fallback) satisfies both.
func (v storedVerdict) reusableForRun(fitOnly bool) bool {
	if !v.isMeasured() {
		return false
	}
	if v.Verdict == "admitted" && !fitOnly {
		return false
	}
	return true
}
