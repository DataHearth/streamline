package restapi

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"net/http"
	"os"
	"strconv"
	"time"

	"github.com/datahearth/streamline/internal/config"
	"github.com/datahearth/streamline/internal/dbbackup"
	"github.com/datahearth/streamline/internal/dbbackup/runner"
)

// codeBackupRunning marks the 409 of a manual backup asked for while one is
// being made: the SPA shows the one in progress instead of an error.
const codeBackupRunning = "backup_running"

// downloadWriteDeadline is how long one write of a download may take. The
// listener's WriteTimeout covers a whole answer, and a large file to a slow
// client takes longer than that.
const downloadWriteDeadline = 2 * time.Minute

func (s *Server) ListBackups(
	ctx context.Context,
	_ ListBackupsRequestObject,
) (ListBackupsResponseObject, error) {
	if err := requireAdmin(ctx); err != nil {
		return ListBackups403JSONResponse{ForbiddenJSONResponse: notAdminResp}, nil
	}
	// The run before the list, so a backup finishing in between is in both
	// rather than in neither.
	run := s.backups.Current()
	all, err := dbbackup.List(s.backupDir)
	if err != nil {
		return nil, err
	}
	cfg := config.Get().Backup
	out := BackupList{
		Items:        backupsToAPI(all),
		PreMigration: cfg.PreMigration,
		Retention: BackupRetention{
			Scheduled:    int(cfg.Retention.Scheduled),
			PreMigration: int(cfg.Retention.PreMigration),
			Manual:       int(cfg.Retention.Manual),
		},
	}
	if run != nil {
		r := backupRunToAPI(*run)
		out.Run = &r
	}
	return ListBackups200JSONResponse{
		BackupListJSONResponse: BackupListJSONResponse(out),
	}, nil
}

func (s *Server) StartBackup(
	ctx context.Context,
	_ StartBackupRequestObject,
) (StartBackupResponseObject, error) {
	if err := requireAdmin(ctx); err != nil {
		return StartBackup403JSONResponse{ForbiddenJSONResponse: notAdminResp}, nil
	}
	run, err := s.backups.Start(ctx)
	switch {
	case errors.Is(err, runner.ErrRunning):
		code := codeBackupRunning
		return StartBackup409JSONResponse{Message: err.Error(), Code: &code}, nil
	case errors.Is(err, context.Canceled):
		return StartBackup409JSONResponse(errSchedulerRefused(
			codeSchedulerStopping, "streamline is shutting down",
		)), nil
	case err != nil:
		return nil, err
	}
	return StartBackup202JSONResponse{
		BackupRunJSONResponse: BackupRunJSONResponse(backupRunToAPI(*run)),
	}, nil
}

func (s *Server) DownloadBackup(
	ctx context.Context,
	req DownloadBackupRequestObject,
) (DownloadBackupResponseObject, error) {
	if err := requireAdmin(ctx); err != nil {
		return DownloadBackup403JSONResponse{
			ForbiddenJSONResponse: notAdminResp,
		}, nil
	}
	gone := DownloadBackup404JSONResponse{
		NotFoundJSONResponse: errNotFound(dbbackup.ErrNotFound.Error()),
	}
	b, err := dbbackup.Find(s.backupDir, req.Name)
	if errors.Is(err, dbbackup.ErrNotFound) {
		return gone, nil
	}
	if err != nil {
		return nil, err
	}
	f, err := os.Open(b.Path)
	if errors.Is(err, fs.ErrNotExist) {
		return gone, nil
	}
	if err != nil {
		return nil, err
	}
	attrs := []any{"backup.name", b.Name, "backup.size_bytes", b.Size}
	header := http.Header{}
	if req.Params.Range != nil {
		header.Set("Range", *req.Params.Range)
		attrs = append(attrs, "backup.range", *req.Params.Range)
	}
	if req.Params.IfRange != nil {
		header.Set("If-Range", *req.Params.IfRange)
	}
	slog.InfoContext(ctx, "database backup downloaded", attrs...)
	return backupDownload{
		file:   f,
		backup: b,
		req: (&http.Request{Method: http.MethodGet, Header: header}).WithContext(
			ctx,
		),
	}, nil
}

// backupDownload streams a backup. The open file stays readable when a delete
// or the retention removes it half-way; Windows refuses that removal instead.
type backupDownload struct {
	file   *os.File
	backup dbbackup.Backup
	// req carries the range headers to http.ServeContent: a strict handler's
	// Visit is not given the request.
	req *http.Request
}

func (d backupDownload) VisitDownloadBackupResponse(w http.ResponseWriter) error {
	defer d.file.Close()
	h := w.Header()
	h.Set("Content-Type", "application/vnd.sqlite3")
	h.Set("Content-Disposition",
		fmt.Sprintf("attachment; filename=%q", d.backup.Name))
	h.Set("Cache-Control", "no-store, private")
	// A name is never reused for other content, so it is its own validator.
	h.Set("ETag", strconv.Quote(d.backup.Name))
	http.ServeContent(
		slowDownloadWriter{w, http.NewResponseController(w)},
		d.req, d.backup.Name, d.backup.CreatedAt, d.file,
	)
	return nil
}

// slowDownloadWriter gives each write its own deadline, so only a client that
// stopped reading is cut.
type slowDownloadWriter struct {
	http.ResponseWriter
	rc *http.ResponseController
}

func (w slowDownloadWriter) Write(p []byte) (int, error) {
	if err := w.rc.SetWriteDeadline(
		time.Now().Add(downloadWriteDeadline),
	); err != nil && !errors.Is(err, http.ErrNotSupported) {
		return 0, err
	}
	return w.ResponseWriter.Write(p)
}

func (s *Server) DeleteBackup(
	ctx context.Context,
	req DeleteBackupRequestObject,
) (DeleteBackupResponseObject, error) {
	if err := requireAdmin(ctx); err != nil {
		return DeleteBackup403JSONResponse{ForbiddenJSONResponse: notAdminResp}, nil
	}
	b, err := dbbackup.Find(s.backupDir, req.Name)
	if err == nil {
		err = os.Remove(b.Path)
	}
	if errors.Is(err, dbbackup.ErrNotFound) || errors.Is(err, fs.ErrNotExist) {
		return DeleteBackup404JSONResponse{
			NotFoundJSONResponse: errNotFound(dbbackup.ErrNotFound.Error()),
		}, nil
	}
	if err != nil {
		return nil, err
	}
	slog.InfoContext(ctx, "database backup deleted",
		"backup.name", b.Name, "backup.size_bytes", b.Size)
	return DeleteBackup204Response{}, nil
}

func backupToAPI(b dbbackup.Backup) Backup {
	return Backup{
		Name:      b.Name,
		Kind:      BackupKind(b.Kind),
		CreatedAt: b.CreatedAt,
		SizeBytes: b.Size,
		//nolint:gosec // a migration timestamp (20261025050514)
		SchemaVersion: int64(b.Version),
	}
}

func backupsToAPI(all []dbbackup.Backup) []Backup {
	out := make([]Backup, 0, len(all))
	for _, b := range all {
		out = append(out, backupToAPI(b))
	}
	return out
}

func backupRunToAPI(r runner.Run) BackupRun {
	out := BackupRun{
		State:        BackupRunState(r.State),
		StartedAt:    r.StartedAt,
		WrittenBytes: r.Written,
		TotalBytes:   r.Total,
	}
	if r.Backup != nil {
		b := backupToAPI(*r.Backup)
		out.Backup = &b
	}
	if len(r.Removed) > 0 {
		removed := backupsToAPI(r.Removed)
		out.Removed = &removed
	}
	if r.Failure != "" {
		e := BackupRunError(r.Failure)
		out.Error = &e
	}
	if r.Needed > 0 {
		out.NeededBytes = &r.Needed
		out.FreeBytes = &r.Free
	}
	return out
}
