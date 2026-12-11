// Package engine implements the core hashing run: it walks a folder tree,
// computes SHA-256 for every regular file and writes one CSV manifest.
//
// Guarantees:
//   - Strictly read-only towards the scanned tree (files are opened O_RDONLY,
//     nothing is ever created or modified under the root).
//   - Per-file errors (permissions, vanished files, I/O errors) never abort
//     the run; they are appended to an error log and the file is skipped.
//   - Runs are resumable: the CSV itself is the record of completed files, a
//     small sidecar checkpoint file marks an unfinished run and remembers the
//     root folder. On resume, files already present in the CSV are skipped.
//   - The engine has no socket calls. Reading SMB or cloud-backed files may
//     cause Windows or a sync provider to use the network outside this process.
package engine

import (
	"container/heap"
	"context"
	"crypto/sha256"
	"encoding/csv"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"
)

type walkItem struct {
	abs, rel string
	entry    sourceEntry
}

type walkHeap []walkItem

func (h walkHeap) Len() int           { return len(h) }
func (h walkHeap) Less(i, j int) bool { return h[i].rel < h[j].rel }
func (h walkHeap) Swap(i, j int)      { h[i], h[j] = h[j], h[i] }
func (h *walkHeap) Push(x any)        { *h = append(*h, x.(walkItem)) }
func (h *walkHeap) Pop() any          { old := *h; n := len(old); x := old[n-1]; *h = old[:n-1]; return x }

// Version of the tool. Overridden at build time via
// -ldflags "-X .../internal/engine.Version=v1.0.0".
var Version = "dev"

// CSV layout. The header is fixed; a resume run refuses to append to a file
// with a different header.
var csvHeader = []string{"relative_path", "size_bytes", "file_hash", "mtime_utc", "source_record_id"}

const (
	checkpointSuffix = ".part.json"
	errorLogSuffix   = "_errors.log"
	readBufSize      = 1 << 20 // 1 MiB
	flushEveryRows   = 64
	flushEvery       = 2 * time.Second
)

// DefaultWorkers is the default number of parallel hashing workers. It is
// deliberately low: on spinning disks (the common case for archive drives)
// parallel reads cause seeking and are often slower than sequential reads.
const DefaultWorkers = 2

// MaxWorkers is enforced by the engine, not merely by its callers. Interfaces
// may offer a smaller range but cannot force unbounded concurrency.
const MaxWorkers = 64

// Options configures a run.
type Options struct {
	Root    string // folder to scan (must exist)
	Output  string // CSV file to write (must not be inside Root)
	Workers int    // parallel hashing workers; <1 means DefaultWorkers
	Fresh   bool   // true: start a new run; existing output artifacts are never replaced
	// RehashExisting verifies every current file instead of reusing compatible
	// rows from an interrupted manifest.
	RehashExisting bool

	// AllowRootMismatch resumes even when the checkpoint records a different
	// root path. Needed when the same external drive reappears under a new
	// drive letter or mount point: relative paths still match, so the resume
	// is correct. Only set when the user confirmed it is the same folder.
	AllowRootMismatch bool

	// afterHashRead is an internal fault-injection hook used by engine tests.
	afterHashRead func(string)
	openErrorLog  func(string) (*os.File, error)
}

// Phase of a run, reported through Progress.
type Phase int

const (
	PhaseScan Phase = iota // counting files (fast pre-pass)
	PhaseHash              // hashing
)

// Progress is a point-in-time snapshot passed to the progress callback.
type Progress struct {
	Phase      Phase
	FilesDone  int64 // hashed + resumed + failed
	FilesTotal int64
	BytesDone  int64
	BytesTotal int64
}

// Result summarises a finished (or cancelled) run.
type Result struct {
	FilesHashed  int64 // hashed during this run
	FilesResumed int64 // skipped because a previous run already hashed them
	FilesFailed  int64 // unreadable, vanished, ... (see error log)
	Skipped      int64 // non-regular entries (symlinks, sockets, ...)
	Warnings     int64 // intentionally omitted non-regular entries and name warnings
	BytesHashed  int64
	FilesTotal   int64
	BytesTotal   int64
	Output       string
	Handover     string // submission CSV; empty for interrupted runs
	ErrorLog     string // "" if no error log was written
	Canceled     bool
	Elapsed      time.Duration
}

// ResumeState describes whether an interrupted run exists for an output file.
type ResumeState struct {
	Resumable    bool   // checkpoint + CSV exist and are consistent
	Root         string // root folder recorded in the checkpoint
	RowCount     int64  // completed rows in the existing CSV
	manifestPath string
}

type checkpoint struct {
	Format     int    `json:"format_version"`
	Version    string `json:"tool_version"`
	Root       string `json:"root"`
	Output     string `json:"output"`
	WorkPath   string `json:"work_path,omitempty"`
	Started    string `json:"started_utc"`
	CSVHeader  string `json:"csv_header"`
	FormatNote string `json:"note"`
}

const manifestFormatVersion = 3

type completedRow struct {
	fields []string
	size   int64
	mtime  time.Time
}

// Validate checks and canonicalizes a proposed run without modifying any
// filesystem content. Run performs these checks again and remains authoritative
// if filesystem state changes after validation.
func Validate(opts Options) (Options, error) {
	if opts.Root == "" || opts.Output == "" {
		return Options{}, fmt.Errorf("root folder and output file are required")
	}
	if opts.Workers < 1 {
		opts.Workers = DefaultWorkers
	}
	if opts.Workers > MaxWorkers {
		return Options{}, fmt.Errorf("workers must not exceed %d", MaxWorkers)
	}
	var err error
	opts.Root, err = resolveExisting(opts.Root)
	if err != nil {
		return Options{}, fmt.Errorf("invalid root folder: %w", err)
	}
	opts.Output, err = resolveOutput(opts.Output)
	if err != nil {
		return Options{}, fmt.Errorf("invalid output path: %w", err)
	}
	if !strings.EqualFold(filepath.Ext(opts.Output), ".csv") {
		return Options{}, fmt.Errorf("output file must end with .csv")
	}
	info, err := os.Stat(opts.Root)
	if err != nil {
		return Options{}, fmt.Errorf("cannot access root folder: %w", err)
	}
	if !info.IsDir() {
		return Options{}, fmt.Errorf("root is not a folder: %s", opts.Root)
	}
	if isWithin(opts.Output, opts.Root) {
		return Options{}, fmt.Errorf("output file must not be inside the scanned folder")
	}
	if fileExists(HandoverPath(opts.Output)) {
		return Options{}, fmt.Errorf("handover CSV already exists; choose a new output filename")
	}
	if di, derr := os.Stat(filepath.Dir(opts.Output)); derr != nil || !di.IsDir() {
		return Options{}, fmt.Errorf("output folder does not exist: %s", filepath.Dir(opts.Output))
	}
	st := CheckResume(opts.Output)
	checkpointExists := fileExists(CheckpointPath(opts.Output))
	if opts.Fresh {
		if fileExists(opts.Output) || checkpointExists || fileExists(ErrorLogPath(opts.Output)) {
			return Options{}, fmt.Errorf("output file or its GAMI sidecars already exist; choose a new output filename")
		}
	} else {
		switch {
		case checkpointExists && !st.Resumable:
			return Options{}, fmt.Errorf("checkpoint or partial manifest is corrupt or incompatible; choose a new output filename")
		case st.Resumable && !(SameRoot(st.Root, opts.Root) || opts.AllowRootMismatch):
			return Options{}, fmt.Errorf("checkpoint belongs to a different source root; confirm the same moved drive or choose a new output filename")
		case !st.Resumable && fileExists(opts.Output):
			return Options{}, fmt.Errorf("output file already exists and is not an interrupted GAMI run; choose a new output filename")
		}
	}
	return opts, nil
}

// CheckpointPath returns the sidecar checkpoint path for an output CSV.
func CheckpointPath(output string) string { return output + checkpointSuffix }

// ErrorLogPath returns the error log path for an output CSV
// (foo.csv -> foo_errors.log).
func ErrorLogPath(output string) string {
	base := strings.TrimSuffix(output, filepath.Ext(output))
	return base + errorLogSuffix
}

// CheckResume inspects output and reports whether an interrupted run can be
// resumed. It never modifies anything.
func CheckResume(output string) ResumeState {
	var st ResumeState
	// Callers may supply a lexical alias for an existing directory. This is
	// common on macOS, where /var resolves to /private/var. Checkpoints record
	// canonical paths, so normalize the requested output before comparing it.
	resolvedOutput, err := resolveOutput(output)
	if err != nil {
		return st
	}
	output = resolvedOutput
	data, err := os.ReadFile(CheckpointPath(output))
	if err != nil {
		return st
	}
	var cp checkpoint
	if json.Unmarshal(data, &cp) != nil || cp.Root == "" || cp.Format != manifestFormatVersion || cp.CSVHeader != strings.Join(csvHeader, ",") {
		return st
	}
	if cp.Output != "" && !SameRoot(cp.Output, output) {
		return st
	}
	manifest := output
	if cp.WorkPath != "" {
		workAbs, err := filepath.Abs(cp.WorkPath)
		if err != nil || !SameRoot(filepath.Dir(workAbs), filepath.Dir(output)) || !strings.HasPrefix(filepath.Base(workAbs), ".gami-manifest-") {
			return st
		}
		if li, err := os.Lstat(workAbs); err == nil && li.Mode().IsRegular() {
			manifest = workAbs
		}
	}
	if _, err := os.Stat(manifest); err != nil {
		return st
	}
	if err := validateRepairableCSV(manifest); err != nil {
		return st
	}
	rows, err := countValidRows(manifest)
	if err != nil {
		return st
	}
	st.Resumable = true
	st.Root = cp.Root
	st.RowCount = rows
	st.manifestPath = manifest
	return st
}

// SameRoot reports whether two cleaned absolute paths refer to the same root,
// using case-insensitive comparison on Windows.
func SameRoot(a, b string) bool {
	a, b = filepath.Clean(a), filepath.Clean(b)
	if runtime.GOOS == "windows" {
		return strings.EqualFold(a, b)
	}
	return a == b
}

// isWithin reports whether path is inside (or equal to) dir. Both must be
// absolute; comparison is lexical, case-insensitive on Windows.
func isWithin(path, dir string) bool {
	path, dir = filepath.Clean(path), filepath.Clean(dir)
	rel, err := filepath.Rel(dir, path)
	if err != nil {
		return false
	}
	if rel == "." {
		return true
	}
	return rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) && !filepath.IsAbs(rel)
}

// job is one file to hash, in deterministic walk order.
type job struct {
	index int64
	rel   string // slash-separated relative path
	abs   string
	size  int64
	mtime time.Time
}

// outcome is the result of hashing one file.
type outcome struct {
	index   int64
	rel     string
	size    int64
	mtime   time.Time
	hash    string
	resumed bool
	err     error // non-nil: file failed, goes to the error log
}

type engineRun struct {
	opts     Options
	rootRef  string
	ctx      context.Context
	progress func(Progress)
	source   sourceAccess
	dest     destinationAccess

	completed *completedCursor // streaming sorted rows available for resume

	filesTotal  atomic.Int64
	bytesTotal  atomic.Int64
	filesDone   atomic.Int64
	bytesDone   atomic.Int64
	filesFailed atomic.Int64 // written by producer and writer goroutines
	skipped     atomic.Int64
	warnings    atomic.Int64

	res Result

	errLogMu  sync.Mutex
	errLog    *os.File
	errLogErr error
}

// Run executes a hashing run. progressFn may be nil; it is called from a
// single goroutine, throttled to roughly one call per 100ms.
//
// Fatal setup problems (bad root, output inside root, unwritable output)
// return an error. Per-file problems never do.
func Run(ctx context.Context, opts Options, progressFn func(Progress)) (Result, error) {
	validated, err := Validate(opts)
	if err != nil {
		return Result{}, err
	}
	return runWithAccess(ctx, validated, progressFn, osSourceAccess{}, osDestinationAccess{}, validated.Root, true, nil)
}

// runWithAccess executes with already validated logical source and destination
// references. The brokered Windows entry point uses opaque source references
// and destination names that cannot be validated with ordinary path APIs.
type preparedResume struct {
	state  ResumeState
	cursor *completedCursor
}

func runWithAccess(ctx context.Context, opts Options, progressFn func(Progress), source sourceAccess, dest destinationAccess, rootRef string, validated bool, prepared *preparedResume) (Result, error) {
	start := time.Now()
	if !validated {
		return Result{}, errors.New("storage run was not validated")
	}
	if progressFn == nil {
		progressFn = func(Progress) {}
	}

	r := &engineRun{opts: opts, rootRef: rootRef, ctx: ctx, progress: progressFn, source: source, dest: dest}
	r.res.Output = opts.Output

	// ---- Resume handling -------------------------------------------------
	resuming := false
	var resumeState ResumeState
	if prepared != nil {
		resuming = true
		resumeState = prepared.state
		r.completed = prepared.cursor
	} else if !opts.Fresh {
		st := CheckResume(opts.Output)
		checkpointExists := fileExists(CheckpointPath(opts.Output))
		switch {
		case checkpointExists && !st.Resumable:
			return Result{}, fmt.Errorf("checkpoint or partial manifest is corrupt or incompatible; choose a new output filename")
		case st.Resumable && (SameRoot(st.Root, opts.Root) || opts.AllowRootMismatch):
			resuming = true
			resumeState = st
		case st.Resumable:
			return Result{}, fmt.Errorf("checkpoint belongs to a different source root; confirm the same moved drive or choose a new output filename")
		case fileExists(opts.Output):
			return Result{}, fmt.Errorf("output file already exists and is not an interrupted GAMI run; choose a new output filename")
		}
	}

	var csvFile *os.File
	var err error
	if resuming && r.completed == nil {
		// Validate before any mutation, then detach aliases/hard links before
		// repairing. The final output is reconstructed from the current tree.
		resumeSource := resumeState.manifestPath
		if err := validateRepairableCSV(resumeSource); err != nil {
			return Result{}, fmt.Errorf("cannot resume existing CSV: %w", err)
		}
		// Detach every resume source before any possible truncation. This also
		// protects against a tampered checkpoint whose work file is a hard link.
		if f, err := detachForAppend(resumeSource, 0o644); err != nil {
			return Result{}, fmt.Errorf("cannot make existing CSV safe: %w", err)
		} else if err := f.Close(); err != nil {
			return Result{}, fmt.Errorf("cannot close existing CSV: %w", err)
		}
		if err := repairTruncatedTail(resumeSource); err != nil {
			return Result{}, fmt.Errorf("cannot repair existing CSV: %w", err)
		}
		r.completed, err = openCompletedCursor(resumeSource)
		if err != nil {
			return Result{}, fmt.Errorf("cannot read existing CSV: %w", err)
		}
		if !SameRoot(resumeSource, opts.Output) {
			defer r.dest.Remove(resumeSource)
		}
	}
	if r.completed != nil {
		defer func() {
			if r.completed != nil {
				_ = r.completed.Close()
			}
		}()
	}
	if prepared != nil && resumeState.manifestPath != opts.Output {
		defer r.dest.Remove(resumeState.manifestPath)
	}
	csvFile, err = r.dest.CreateWork(opts.Output)
	if err != nil {
		return Result{}, fmt.Errorf("cannot create working manifest: %w", err)
	}
	workPath := csvFile.Name()
	defer r.dest.Remove(workPath)
	defer csvFile.Close()
	// Every run reconstructs a complete current-tree manifest.
	if _, err := csvFile.Write(utf8BOM); err != nil {
		csvFile.Close()
		return Result{}, fmt.Errorf("cannot write output file: %w", err)
	}
	headerWriter := csv.NewWriter(csvFile)
	headerWriter.UseCRLF = true
	_ = headerWriter.Write(csvHeader)
	headerWriter.Flush()
	if err := headerWriter.Error(); err != nil {
		csvFile.Close()
		return Result{}, fmt.Errorf("cannot write output file: %w", err)
	}

	// Checkpoint marks "run in progress". Removed only on full success.
	cp := checkpoint{
		Format:     manifestFormatVersion,
		Version:    Version,
		Root:       opts.Root,
		Output:     opts.Output,
		WorkPath:   workPath,
		Started:    time.Now().UTC().Format(time.RFC3339),
		CSVHeader:  strings.Join(csvHeader, ","),
		FormatNote: "temporary file; marks an interrupted hashing run so it can be resumed. Safe to delete.",
	}
	// Always (re)written so the recorded root stays current — e.g. after an
	// external drive came back under a different drive letter.
	cpData, _ := json.MarshalIndent(cp, "", "  ")
	if err := r.dest.WriteSidecar(CheckpointPath(opts.Output), cpData, resuming); err != nil {
		csvFile.Close()
		return Result{}, fmt.Errorf("cannot write checkpoint file: %w", err)
	}
	// The second traversal recreates the complete warning/error set, including
	// on resume. Remove only the external directory entry, never truncate it.
	if resuming {
		if err := r.dest.Remove(ErrorLogPath(opts.Output)); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return Result{}, fmt.Errorf("cannot reset error log: %w", err)
		}
	}

	defer func() {
		if r.errLog != nil {
			_ = r.errLog.Close()
		}
	}()

	// ---- Pass 1: count files and bytes (for the progress display) --------
	r.progress(Progress{Phase: PhaseScan})
	scanTick := time.Now()
	err = r.walk(func(rel, abs string, info fs.FileInfo) error {
		r.filesTotal.Add(1)
		r.bytesTotal.Add(info.Size())
		if time.Since(scanTick) > 100*time.Millisecond {
			scanTick = time.Now()
			r.progress(Progress{Phase: PhaseScan, FilesTotal: r.filesTotal.Load(), BytesTotal: r.bytesTotal.Load()})
		}
		return nil
	}, false)
	if err != nil {
		return Result{}, err
	}
	if r.ctx.Err() != nil {
		if r.completed != nil {
			if err := r.completed.Close(); err != nil {
				return Result{}, fmt.Errorf("cannot close resume manifest: %w", err)
			}
			r.completed = nil
		}
		if err := csvFile.Sync(); err != nil {
			return Result{}, fmt.Errorf("cannot flush canceled manifest: %w", err)
		}
		if err := csvFile.Close(); err != nil {
			return Result{}, fmt.Errorf("cannot close canceled manifest: %w", err)
		}
		if err := r.dest.Publish(workPath, opts.Output, resuming); err != nil {
			return Result{}, fmt.Errorf("cannot publish canceled manifest: %w", err)
		}
		cp.WorkPath = ""
		cpData, _ = json.MarshalIndent(cp, "", "  ")
		if err := r.dest.WriteSidecar(CheckpointPath(opts.Output), cpData, true); err != nil {
			return Result{}, fmt.Errorf("cannot update canceled checkpoint: %w", err)
		}
		r.res.Canceled = true
		r.res.Elapsed = time.Since(start)
		return r.res, nil
	}
	r.res.FilesTotal = r.filesTotal.Load()
	r.res.BytesTotal = r.bytesTotal.Load()

	// ---- Pass 2: hash ------------------------------------------------------
	jobs := make(chan job, 4*opts.Workers)
	results := make(chan outcome, 4*opts.Workers)
	window := make(chan struct{}, max(8, 8*opts.Workers))

	var wg sync.WaitGroup
	for i := 0; i < opts.Workers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			r.worker(jobs, results)
		}()
	}

	// Progress reporter.
	repCtx, repCancel := context.WithCancel(context.Background())
	var repWG sync.WaitGroup
	repWG.Add(1)
	go func() {
		defer repWG.Done()
		t := time.NewTicker(100 * time.Millisecond)
		defer t.Stop()
		for {
			select {
			case <-repCtx.Done():
				return
			case <-t.C:
				r.progress(r.snapshot())
			}
		}
	}()

	// Writer goroutine: emits rows in deterministic walk order.
	var writeErr error
	var writerWG sync.WaitGroup
	writerWG.Add(1)
	go func() {
		defer writerWG.Done()
		writeErr = r.writeLoop(csvFile, results, window)
	}()

	// Producer: walk again with identical order, enqueue jobs.
	var index int64
	prodErr := r.walk(func(rel, abs string, info fs.FileInfo) error {
		var old completedRow
		var done bool
		if r.completed != nil {
			var matchErr error
			old, done, matchErr = r.completed.match(rel)
			if matchErr != nil {
				return matchErr
			}
		}
		if done && !opts.RehashExisting && old.size == info.Size() && old.mtime.Equal(info.ModTime()) {
			select {
			case window <- struct{}{}:
			case <-r.ctx.Done():
				return nil
			}
			select {
			case results <- outcome{index: index, rel: rel, size: old.size, mtime: old.mtime, hash: old.fields[2], resumed: true}:
				index++
				r.filesDone.Add(1)
				r.bytesDone.Add(info.Size())
			case <-r.ctx.Done():
				<-window
			}
			return nil
		}
		select {
		case window <- struct{}{}:
		case <-r.ctx.Done():
			return nil
		}
		select {
		case jobs <- job{index: index, rel: rel, abs: abs, size: info.Size(), mtime: info.ModTime()}:
			index++
		case <-r.ctx.Done():
			<-window
		}
		return nil
	}, true)
	close(jobs)
	wg.Wait()
	close(results)
	writerWG.Wait()
	repCancel()
	repWG.Wait()
	r.res.FilesFailed = r.filesFailed.Load()
	r.res.Skipped = r.skipped.Load()
	r.res.Warnings = r.warnings.Load()

	if prodErr != nil {
		return Result{}, prodErr
	}
	if writeErr != nil {
		return Result{}, fmt.Errorf("cannot write output file: %w", writeErr)
	}
	if r.errLogErr != nil {
		return Result{}, fmt.Errorf("cannot write error log: %w", r.errLogErr)
	}
	if r.completed != nil {
		if err := r.completed.Close(); err != nil {
			return Result{}, fmt.Errorf("cannot close resume manifest: %w", err)
		}
		r.completed = nil
	}

	if err := csvFile.Sync(); err != nil {
		return Result{}, fmt.Errorf("cannot flush output file: %w", err)
	}
	if err := csvFile.Close(); err != nil {
		return Result{}, fmt.Errorf("cannot close output file: %w", err)
	}
	if r.errLog != nil {
		if err := r.errLog.Sync(); err != nil {
			return Result{}, fmt.Errorf("cannot flush error log: %w", err)
		}
		if err := r.errLog.Close(); err != nil {
			return Result{}, fmt.Errorf("cannot close error log: %w", err)
		}
		r.errLog = nil
	} else if resuming {
		_ = r.dest.Remove(ErrorLogPath(opts.Output))
	}
	if err := r.dest.Publish(workPath, opts.Output, resuming); err != nil {
		return Result{}, fmt.Errorf("cannot publish output file: %w", err)
	}
	cp.WorkPath = ""
	cpData, _ = json.MarshalIndent(cp, "", "  ")
	if err := r.dest.WriteSidecar(CheckpointPath(opts.Output), cpData, true); err != nil {
		return Result{}, fmt.Errorf("cannot finalize checkpoint: %w", err)
	}

	r.res.Elapsed = time.Since(start)
	if r.ctx.Err() != nil {
		r.res.Canceled = true
		r.progress(r.snapshot())
		return r.res, nil
	}
	if r.res.FilesFailed == 0 {
		if err := writeHandover(r.dest, opts.Output); err != nil {
			return Result{}, fmt.Errorf("cannot write handover CSV: %w", err)
		}
		r.res.Handover = HandoverPath(opts.Output)
	}

	// Success: remove the checkpoint marker.
	if err := r.dest.Remove(CheckpointPath(opts.Output)); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return Result{}, fmt.Errorf("cannot remove checkpoint file: %w", err)
	}
	r.progress(Progress{
		Phase: PhaseHash, FilesDone: r.res.FilesTotal, FilesTotal: r.res.FilesTotal,
		BytesDone: r.res.BytesTotal, BytesTotal: r.res.BytesTotal,
	})
	return r.res, nil
}

func (r *engineRun) snapshot() Progress {
	return Progress{
		Phase:      PhaseHash,
		FilesDone:  r.filesDone.Load(),
		FilesTotal: r.filesTotal.Load(),
		BytesDone:  r.bytesDone.Load(),
		BytesTotal: r.bytesTotal.Load(),
	}
}

// walk traverses the tree depth-first with entries sorted byte-wise, so both
// passes and any two runs see files in the same order. fn is called for
// regular files only. When logIssues is true, unreadable directories and
// skipped non-regular entries are recorded in the error log.
func (r *engineRun) walk(fn func(rel, abs string, info fs.FileInfo) error, logIssues bool) error {
	q := &walkHeap{}
	heap.Init(q)
	addDir := func(abs, rel string) error {
		dir, err := r.source.OpenDir(abs)
		if err != nil {
			if logIssues {
				r.filesFailed.Add(1)
				return r.logIssue("ERROR", "FOLDER_READ_FAILED", rel, fmt.Errorf("cannot read folder: %w", err))
			}
			return nil
		}
		defer dir.Close()
		encodedNames := make(map[string]string)
		for {
			if r.ctx.Err() != nil {
				return nil
			}
			entries, readErr := dir.ReadDir(1024)
			for _, e := range entries {
				if r.ctx.Err() != nil {
					return nil
				}
				name := encodeNameSpecials(e.Name())
				if prior, exists := encodedNames[name]; exists && prior != e.Name() {
					if logIssues {
						r.filesFailed.Add(1)
						collisionRel := name
						if rel != "" {
							collisionRel = rel + "/" + name
						}
						if err := r.logIssue("ERROR", "PATH_ENCODING_COLLISION", collisionRel,
							fmt.Errorf("two source names encode identically: %s and %s", strconv.Quote(prior), strconv.Quote(e.Name()))); err != nil {
							return err
						}
					}
					continue
				}
				encodedNames[name] = e.Name()
				childRel := name
				if rel != "" {
					childRel = rel + "/" + name
				}
				if containsUnsafeNameBytes(e.Name()) && logIssues {
					r.warnings.Add(1)
					if err := r.logIssue("WARNING", "FILENAME_ENCODED", childRel,
						fmt.Errorf("filename encoded; raw name: %s", strconv.Quote(e.Name()))); err != nil {
						return err
					}
				}
				heap.Push(q, walkItem{abs: e.Ref(), rel: childRel, entry: e})
			}
			if errors.Is(readErr, io.EOF) {
				return nil
			}
			if readErr != nil {
				if logIssues {
					r.filesFailed.Add(1)
					return r.logIssue("ERROR", "FOLDER_READ_FAILED", rel, fmt.Errorf("cannot read folder: %w", readErr))
				}
				return nil
			}
		}
	}
	if err := addDir(r.rootRef, ""); err != nil {
		return err
	}
	for q.Len() > 0 {
		if r.ctx.Err() != nil {
			return nil
		}
		item := heap.Pop(q).(walkItem)
		if r.source.IsExcluded(item.abs, r.opts.Output) {
			continue
		}
		e := item.entry
		linkLike, linkErr := e.LinkLike()
		if linkErr != nil {
			if logIssues {
				r.filesFailed.Add(1)
				if err := r.logIssue("ERROR", "FILE_METADATA_FAILED", item.rel,
					fmt.Errorf("cannot inspect entry attributes: %w", linkErr)); err != nil {
					return err
				}
			}
			continue
		}
		switch {
		case linkLike:
			if logIssues {
				r.skipped.Add(1)
				r.warnings.Add(1)
				if err := r.logIssue("WARNING", "LINK_ENTRY_SKIPPED", item.rel,
					fmt.Errorf("skipped: link, junction, or reparse point")); err != nil {
					return err
				}
			}
		case e.IsDir():
			if err := addDir(item.abs, item.rel); err != nil {
				return err
			}
		case !e.Type().IsRegular():
			if logIssues {
				r.skipped.Add(1)
				r.warnings.Add(1)
				if err := r.logIssue("WARNING", "SPECIAL_ENTRY_SKIPPED", item.rel,
					fmt.Errorf("skipped: not a regular file (%s)", entryTypeName(e.Type()))); err != nil {
					return err
				}
			}
		default:
			info, err := e.Info()
			if err != nil {
				if logIssues {
					r.filesFailed.Add(1)
					r.filesDone.Add(1)
					if err := r.logIssue("ERROR", "FILE_METADATA_FAILED", item.rel,
						fmt.Errorf("cannot read file attributes: %w", err)); err != nil {
						return err
					}
				}
				continue
			}
			if err := fn(item.rel, item.abs, info); err != nil {
				return err
			}
		}
	}
	return nil
}

func entryTypeName(m fs.FileMode) string {
	switch {
	case m&fs.ModeSymlink != 0:
		return "symlink"
	case m&fs.ModeDevice != 0:
		return "device"
	case m&fs.ModeNamedPipe != 0:
		return "named pipe"
	case m&fs.ModeSocket != 0:
		return "socket"
	default:
		return m.Type().String()
	}
}

// worker hashes files from jobs and sends outcomes to results.
func (r *engineRun) worker(jobs <-chan job, results chan<- outcome) {
	buf := make([]byte, readBufSize)
	for j := range jobs {
		if r.ctx.Err() != nil {
			// Drain quickly on cancel; unprocessed files stay unhashed and
			// will be picked up on resume.
			continue
		}
		out := outcome{index: j.index, rel: j.rel, size: j.size, mtime: j.mtime}
		hashed, err := r.hashFile(j.abs, buf)
		if err != nil {
			out.err = err
			// Keep the progress bar honest: count the unread remainder.
			r.bytesDone.Add(j.size - hashed.bytes)
		} else {
			out.hash = hashed.sum
			out.size = hashed.bytes
			out.mtime = hashed.mtime
		}
		r.filesDone.Add(1)
		select {
		case results <- out:
		case <-r.ctx.Done():
			// Writer may already be gone; do not block.
			select {
			case results <- out:
			default:
			}
		}
	}
}

type hashed struct {
	sum   string
	bytes int64
	mtime time.Time
}

var errFileChanged = errors.New("file changed while hashing")

// hashFile opens a file strictly read-only, hashes it, and verifies metadata
// from the same open handle before and after the read. One unstable attempt is
// retried; a second is reported rather than accepted.
func (r *engineRun) hashFile(abs string, buf []byte) (hashed, error) {
	for attempt := 0; attempt < 2; attempt++ {
		got, err := r.hashFileOnce(abs, buf)
		if !errors.Is(err, errFileChanged) {
			return got, err
		}
		// The failed attempt does not count toward logical byte progress.
		r.bytesDone.Add(-got.bytes)
		if attempt == 1 {
			return got, err
		}
	}
	return hashed{}, errFileChanged
}

func (r *engineRun) hashFileOnce(abs string, buf []byte) (hashed, error) {
	f, err := r.source.OpenRead(abs)
	if err != nil {
		return hashed{}, err
	}
	defer f.Close()
	before, err := f.Stat()
	if err != nil {
		return hashed{}, err
	}
	if !before.Mode().IsRegular() {
		return hashed{}, fmt.Errorf("not a regular file after open")
	}
	sum, n, err := hashStream(r.ctx, f, buf, &r.bytesDone)
	if err != nil {
		return hashed{bytes: n}, err
	}
	if r.opts.afterHashRead != nil {
		r.opts.afterHashRead(abs)
	}
	after, err := f.Stat()
	if err != nil {
		return hashed{bytes: n}, err
	}
	got := hashed{sum: sum, bytes: n, mtime: after.ModTime()}
	if before.Size() != after.Size() || !before.ModTime().Equal(after.ModTime()) || n != after.Size() {
		return got, errFileChanged
	}
	// The open handle may remain readable after its directory entry is deleted
	// or replaced. Verify that the path still names this same file before
	// accepting the digest.
	current, err := r.source.Lstat(abs)
	if err != nil || !current.Mode().IsRegular() || !r.source.SameFile(before, current) {
		return got, errFileChanged
	}
	return got, nil
}

// hashStream is independent of filesystem paths. A contained storage adapter
// can supply a brokered read stream while the surrounding engine keeps its
// metadata stability and manifest checks.
func hashStream(ctx context.Context, source io.Reader, buf []byte, progress *atomic.Int64) (string, int64, error) {
	h := sha256.New()
	var n int64
	for {
		if err := ctx.Err(); err != nil {
			return "", n, err
		}
		read, readErr := source.Read(buf)
		if read > 0 {
			if _, err := h.Write(buf[:read]); err != nil {
				return "", n, err
			}
			n += int64(read)
			progress.Add(int64(read))
		}
		if readErr == io.EOF {
			return hex.EncodeToString(h.Sum(nil)), n, nil
		}
		if readErr != nil {
			return "", n, readErr
		}
	}
}

// HashReader computes the same streamed SHA-256 used by Run from a caller's
// read-only stream. It does not validate the stream's file identity, metadata,
// or source/destination containment; a storage adapter must do those checks
// before accepting a manifest row.
func HashReader(ctx context.Context, source io.Reader) (string, int64, error) {
	var progress atomic.Int64
	return hashStream(ctx, source, make([]byte, readBufSize), &progress)
}

// writeLoop receives outcomes and writes CSV rows in walk order (buffering
// out-of-order results), flushing regularly so a crash loses little work.
func (r *engineRun) writeLoop(f *os.File, results <-chan outcome, window chan struct{}) error {
	w := csv.NewWriter(f)
	w.UseCRLF = true
	pending := map[int64]outcome{}
	var next int64
	rowsSinceFlush := 0
	lastFlush := time.Now()

	emit := func(o outcome) error {
		defer func() { <-window }()
		if o.err != nil {
			if errors.Is(o.err, context.Canceled) {
				return nil // not a real file error, just shutdown
			}
			r.filesFailed.Add(1)
			code := "FILE_READ_FAILED"
			if errors.Is(o.err, errFileChanged) {
				code = "FILE_CHANGED"
			}
			if err := r.logIssue("ERROR", code, o.rel, o.err); err != nil {
				return err
			}
			return nil
		}
		if o.resumed {
			r.res.FilesResumed++
		} else {
			r.res.FilesHashed++
			r.res.BytesHashed += o.size
		}
		err := w.Write(ManifestFields(o.rel, o.size, o.hash, o.mtime))
		if err != nil {
			return err
		}
		rowsSinceFlush++
		if rowsSinceFlush >= flushEveryRows || time.Since(lastFlush) > flushEvery {
			w.Flush()
			if err := w.Error(); err != nil {
				return err
			}
			if err := f.Sync(); err != nil {
				return err
			}
			rowsSinceFlush = 0
			lastFlush = time.Now()
		}
		return nil
	}

	for o := range results {
		pending[o.index] = o
		for {
			p, ok := pending[next]
			if !ok {
				break
			}
			delete(pending, next)
			next++
			if err := emit(p); err != nil {
				// Output disk failed: drain and report.
				for range pending {
					<-window
				}
				for range results {
					<-window
				}
				return err
			}
		}
	}
	// On cancel there may be a gap in indices; everything after the gap is
	// dropped and will be re-hashed on resume (correctness over speed).
	w.Flush()
	return w.Error()
}

// logIssue appends one structured line to the error log (created on first
// use). Logging is part of correctness: failures are returned, never ignored.
func (r *engineRun) logIssue(severity, code, rel string, issue error) error {
	r.errLogMu.Lock()
	defer r.errLogMu.Unlock()
	if r.errLogErr != nil {
		return r.errLogErr
	}
	if r.errLog == nil {
		openLog := r.opts.openErrorLog
		if openLog == nil {
			openLog = r.dest.OpenErrorLog
		}
		f, ferr := openLog(ErrorLogPath(r.opts.Output))
		if ferr != nil {
			r.errLogErr = ferr
			return ferr
		}
		r.errLog = f
		r.res.ErrorLog = ErrorLogPath(r.opts.Output)
	}
	line := fmt.Sprintf("%s\t%s\t%s\t%s\t%s\n",
		time.Now().UTC().Format(time.RFC3339Nano), severity, code, strconv.Quote(rel), safeIssueText(issue))
	if _, err := r.errLog.WriteString(line); err != nil {
		r.errLogErr = err
		return err
	}
	if err := r.errLog.Sync(); err != nil {
		r.errLogErr = err
		return err
	}
	return nil
}

// safeIssueText keeps diagnostics useful without leaking absolute source
// paths. The relative path is already recorded in its own structured field.
func safeIssueText(issue error) string {
	var pathErr *os.PathError
	if errors.As(issue, &pathErr) {
		return pathErr.Op + ": " + pathErr.Err.Error()
	}
	var linkErr *os.LinkError
	if errors.As(issue, &linkErr) {
		return linkErr.Op + ": " + linkErr.Err.Error()
	}
	return issue.Error()
}

func fileExists(p string) bool {
	_, err := os.Stat(p)
	return err == nil
}

// relBase returns the last component of a slash-separated relative path
// (the sanitized filename, matching the relative_path column exactly).
func relBase(rel string) string {
	if i := strings.LastIndexByte(rel, '/'); i >= 0 {
		return rel[i+1:]
	}
	return rel
}

// encodeNameSpecials returns s with literal percent signs, every byte that is not part of a valid
// UTF-8 sequence, every control character (U+0000..U+001F) and DEL replaced
// by %XX. Ordinary names — including umlauts, spaces, commas, quotes and
// other Unicode — pass through unchanged.
func encodeNameSpecials(s string) string {
	isControl := func(r rune) bool { return r < 0x20 || r == 0x7F }
	if utf8.ValidString(s) && !strings.ContainsFunc(s, isControl) && !strings.Contains(s, "%") {
		return s
	}
	var b strings.Builder
	for i := 0; i < len(s); {
		r, size := utf8.DecodeRuneInString(s[i:])
		switch {
		case s[i] == '%':
			b.WriteString("%25")
		case (r == utf8.RuneError && size == 1) || isControl(r):
			fmt.Fprintf(&b, "%%%02X", s[i])
		default:
			b.WriteString(s[i : i+size])
		}
		i += size
	}
	return b.String()
}

// EncodeManifestRelativePath applies the engine's filename encoding to each
// slash-separated component supplied by a storage broker. The caller must
// establish that the input is a safe relative path before using this for a
// manifest row; encoding is not a path-validation or access-control check.
func EncodeManifestRelativePath(raw string) string {
	parts := strings.Split(raw, "/")
	for i := range parts {
		parts[i] = encodeNameSpecials(parts[i])
	}
	return strings.Join(parts, "/")
}

func containsUnsafeNameBytes(s string) bool {
	isControl := func(r rune) bool { return r < 0x20 || r == 0x7F }
	return !utf8.ValidString(s) || strings.ContainsFunc(s, isControl)
}
