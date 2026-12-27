package pilot

import (
	"bufio"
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

type pilotSlot struct {
	Task int
	Arm  string
	Rep  int
}

type pilotCellSpec struct {
	Schema         string   `json:"schema"`
	Harness        string   `json:"harness"`
	HarnessDigest  string   `json:"harness_digest"`
	TackRev        string   `json:"tack_rev,omitempty"`
	Arm            string   `json:"arm"`
	Rep            int      `json:"rep"`
	Settings       []string `json:"settings,omitempty"`
	NoTitle        bool     `json:"no_title,omitempty"`
	KenMCP         string   `json:"ken_mcp,omitempty"`
	KenModel       string   `json:"ken_model,omitempty"`
	Screen         bool     `json:"screen,omitempty"`
	ServerModel    string   `json:"server_model"`
	ServerContext  int      `json:"server_context"`
	ServerOptions  []string `json:"server_options,omitempty"`
	ServeDigest    string   `json:"serve_digest,omitempty"`
	ModelDigest    string   `json:"model_digest,omitempty"`
	ServerIdentity string   `json:"server_identity,omitempty"`
	Task           int      `json:"task"`
	Repo           string   `json:"repo"`
	Commit         string   `json:"commit"`
	Base           string   `json:"base"`
	StatementSHA   string   `json:"statement_sha"`
	Oracle         []string `json:"oracle,omitempty"`
	CapNanos       int64    `json:"cap_nanos"`
}

func taskSchedule(o Options, place int, t Task) ([]Arm, []int) {
	arms, reps := ArmOrder(t.N, o.A0, o.A0k), []int{0, 0}
	switch {
	case o.Screen:
		a1 := Arm{Name: "A1"}
		if len(o.A1Arms) == 1 {
			a1 = o.A1Arms[0]
		}
		a0 := o.A0
		a0.Opencode = true
		arms = ScreenOrder(place+1, a0, a1)
	case len(o.A1Arms) >= 2:
		arms, reps = interleave(o.A1Arms, o.A1Reps)
	case len(o.A1Arms) == 1:
		arms, reps = loneOrder(o.A1Arms[0], o.A1Reps)
	case o.A1 != "":
		arms, reps = []Arm{{Name: "A1"}}, []int{0}
	}
	return arms, reps
}

func isPairedJob(o Options) bool {
	return o.A1 == "" || o.Screen || len(o.A1Arms) >= 2
}

func pilotCellKey(o Options, t Task, arm Arm, rep int, digests map[string]string) string {
	tackArm := o.A1 != "" && !arm.Opencode
	settings := slices.Clone(arm.Settings)
	slices.Sort(settings)
	srvOpts := slices.Clone(o.ServerOptions)
	slices.Sort(srvOpts)
	var oracle []string
	if t.Verified != nil {
		oracle = slices.Clone(t.Verified.Oracle)
		slices.Sort(oracle)
	}
	stSum := sha256.Sum256([]byte(t.Statement))
	spec := pilotCellSpec{
		Schema:         "pilot-cell/v1",
		Arm:            arm.Name,
		Rep:            rep,
		Settings:       settings,
		Screen:         o.Screen,
		ServerModel:    o.Server.Model,
		ServerContext:  o.Server.Context,
		ServerOptions:  srvOpts,
		ServeDigest:    pilotDigest(o.ServeBin, digests),
		ModelDigest:    pilotDigest(o.ModelPath, digests),
		ServerIdentity: o.ServerIdentity,
		Task:           t.N,
		Repo:           t.Repo,
		Commit:         t.Commit,
		Base:           t.Base,
		StatementSHA:   hex.EncodeToString(stSum[:16]),
		Oracle:         oracle,
		CapNanos:       o.Cap.Nanoseconds(),
	}
	if tackArm {
		spec.Harness = "tack"
		spec.HarnessDigest = pilotDigest(o.A1, digests)
		spec.TackRev = o.TackRev
	} else {
		spec.Harness = "opencode"
		spec.HarnessDigest = pilotDigest(o.Opencode, digests)
		spec.NoTitle = arm.NoTitle
		spec.KenMCP = pilotDigest(arm.KenMCP, digests)
		spec.KenModel = pilotDigest(arm.KenModel, digests)
	}
	b, _ := json.Marshal(spec)
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:12])
}

func pilotDigest(path string, cache map[string]string) string {
	if path == "" {
		return ""
	}
	clean := filepath.Clean(path)
	if cache != nil {
		if d, ok := cache[clean]; ok {
			return d
		}
	}
	d := computePilotPathDigest(clean, 0)
	if cache != nil {
		cache[clean] = d
	}
	return d
}

func computePilotPathDigest(clean string, depth int) string {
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
			fmt.Fprintf(h, "%s=%s\n", e.Name(), computePilotPathDigest(filepath.Join(clean, e.Name()), depth+1))
		}
		return "dir:" + hex.EncodeToString(h.Sum(nil)[:16])
	}
	f, err := os.Open(clean)
	if err != nil {
		return fmt.Sprintf("stat:%d", fi.Size())
	}
	defer f.Close()
	const fullLimit = 64 << 20
	const chunk = 1 << 20
	size := fi.Size()
	h := sha256.New()
	if size <= fullLimit {
		if _, err := io.Copy(h, f); err != nil {
			return fmt.Sprintf("stat:%d", size)
		}
		return "sha256:" + hex.EncodeToString(h.Sum(nil))
	}
	var sz [8]byte
	binary.LittleEndian.PutUint64(sz[:], uint64(size))
	h.Write(sz[:])
	buf := make([]byte, chunk)
	for _, off := range []int64{0, size/2 - chunk/2, size - chunk} {
		n, _ := f.ReadAt(buf, max(0, off))
		h.Write(buf[:n])
	}
	return "sampled:" + hex.EncodeToString(h.Sum(nil))
}

type pilotResumePlan struct {
	skipTask map[int]bool
	skipSlot map[pilotSlot]bool
}

// preparePilotResume inspects Out/results.jsonl when Options.Resume is set. In paired jobs (A0/A0k, Screen, multi-arm
// A1Arms), a task is skipped only when every scheduled (arm, rep) of that task already has a counted record matching
// the current CellKey; any partially completed or mismatched paired task has its orphaned counted records marked void
// so the whole task re-runs in one session without duplicating counted runs in calreport or p1screen. In single-arm
// jobs, individual (task, arm, rep) slots with matching CellKey are skipped.
func preparePilotResume(o Options, digests map[string]string) (pilotResumePlan, error) {
	plan := pilotResumePlan{
		skipTask: make(map[int]bool),
		skipSlot: make(map[pilotSlot]bool),
	}
	if !o.Resume {
		return plan, nil
	}
	resultsPath := filepath.Join(o.Out, "results.jsonl")
	f, err := os.Open(resultsPath)
	if err != nil {
		if os.IsNotExist(err) {
			return plan, nil
		}
		return plan, err
	}
	var recs []Record
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 1<<20), 1<<26)
	lineNo := 0
	for sc.Scan() {
		lineNo++
		if strings.TrimSpace(sc.Text()) == "" {
			continue
		}
		var r Record
		if err := json.Unmarshal(sc.Bytes(), &r); err != nil {
			f.Close()
			return plan, fmt.Errorf("%s:%d: %w", resultsPath, lineNo, err)
		}
		recs = append(recs, r)
	}
	if err := sc.Err(); err != nil {
		f.Close()
		return plan, err
	}
	f.Close()
	if len(recs) == 0 {
		return plan, nil
	}

	countedIdx := make(map[pilotSlot][]int)
	for idx, r := range recs {
		if r.Run.Void != "" || r.OracleErr != "" {
			continue
		}
		slot := pilotSlot{Task: r.Task, Arm: r.Run.Arm, Rep: r.Rep}
		countedIdx[slot] = append(countedIdx[slot], idx)
	}

	paired := isPairedJob(o)
	dirty := false
	voidIndex := func(idx int, why string) {
		recs[idx].Run.Void = why
		recs[idx].Pass = false
		recs[idx].CappedSecs = 0
		dirty = true
	}

	for place, t := range o.Tasks {
		arms, reps := taskSchedule(o, place, t)
		if paired {
			allMatch := true
			anyMismatch := false
			for i, arm := range arms {
				slot := pilotSlot{Task: t.N, Arm: arm.Name, Rep: reps[i]}
				wantKey := pilotCellKey(o, t, arm, reps[i], digests)
				idxs := countedIdx[slot]
				if len(idxs) != 1 || recs[idxs[0]].CellKey != wantKey {
					allMatch = false
					if len(idxs) > 0 && recs[idxs[0]].CellKey != wantKey {
						anyMismatch = true
					}
				}
			}
			if allMatch {
				plan.skipTask[t.N] = true
				continue
			}
			why := "resume: incomplete paired task re-run whole"
			if anyMismatch {
				why = "resume: paired task input changed; re-run whole"
			}
			for idx := range recs {
				if recs[idx].Task == t.N && recs[idx].Run.Void == "" {
					voidIndex(idx, why)
				}
			}
			for i, arm := range arms {
				_ = os.RemoveAll(runDir(o.Out, t, arm, reps[i]))
			}
			continue
		}

		// Single-arm job: each (task, arm, rep) slot is independent.
		for i, arm := range arms {
			slot := pilotSlot{Task: t.N, Arm: arm.Name, Rep: reps[i]}
			wantKey := pilotCellKey(o, t, arm, reps[i], digests)
			idxs := countedIdx[slot]
			if len(idxs) == 1 && recs[idxs[0]].CellKey == wantKey {
				plan.skipSlot[slot] = true
				continue
			}
			for _, idx := range idxs {
				voidIndex(idx, "resume: cell_key changed")
			}
			_ = os.RemoveAll(runDir(o.Out, t, arm, reps[i]))
		}
	}

	if dirty {
		if err := rewritePilotRecords(resultsPath, recs); err != nil {
			return plan, err
		}
	}
	return plan, nil
}

func rewritePilotRecords(resultsPath string, recs []Record) error {
	tmp, err := os.CreateTemp(filepath.Dir(resultsPath), "results.jsonl.tmp.*")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	enc := json.NewEncoder(tmp)
	for _, r := range recs {
		if err := enc.Encode(r); err != nil {
			tmp.Close()
			os.Remove(tmpName)
			return err
		}
	}
	if err := tmp.Close(); err != nil {
		os.Remove(tmpName)
		return err
	}
	return os.Rename(tmpName, resultsPath)
}
