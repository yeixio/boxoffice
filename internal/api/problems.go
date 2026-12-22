package api

import (
	"errors"
	"net/http"
	"strconv"

	"github.com/yeixio/boxoffice/internal/library"
	"github.com/yeixio/boxoffice/internal/problems"
	"github.com/yeixio/boxoffice/internal/store"
)

// Problem files: what in the movie and TV library folders needs a hand,
// and the fixes for it. See package problems.
func (s *Server) problemRoutes() []route {
	return []route{
		{"GET /api/v1/problems", true, s.problemFiles},
		{"POST /api/v1/problems/look", true, s.lookForProblems},
		{"POST /api/v1/problems/fix", true, s.fixProblems},
		{"GET /api/v1/problems/fixes", true, s.problemFixes},
		{"POST /api/v1/problems/fixes/{id}/putback", true, s.putBackFix},
		{"POST /api/v1/problems/fixes/{id}/delete", true, s.deleteFixOriginals},
		{"POST /api/v1/problems/fixes/decide", true, s.decideFixes},
		{"GET /api/v1/renames/plan", true, s.renamePlan},
		{"GET /api/v1/renames", true, s.renameStatus},
		{"POST /api/v1/renames", true, s.renameFiles},
	}
}

type problemsResponse struct {
	Status problems.Status    `json:"status"`
	Report *problems.Report   `json:"report"`
	Fixes  []store.ProblemFix `json:"fixes"`
}

func (s *Server) problemFiles(w http.ResponseWriter, r *http.Request) error {
	st, rep := s.Problems.State()
	fixes, err := s.Store.ProblemFixes(r.Context(), 20)
	if err != nil {
		return err
	}
	for i := range fixes {
		problems.Reason(&fixes[i])
	}
	return writeJSON(w, http.StatusOK, problemsResponse{st, rep, fixes})
}

// decideFixes puts back, or deletes for good, many fixes' originals at
// once, in the background. Deleting must say how much it expects to
// delete, as shown, so it can't delete more than the admin saw.
func (s *Server) decideFixes(w http.ResponseWriter, r *http.Request) error {
	var req struct {
		IDs    []int64 `json:"ids"`
		Action string  `json:"action"`
		// ExpectSize is the size of the originals shown, for delete.
		ExpectSize int64 `json:"expectSize"`
	}
	if err := readJSON(r, &req); err != nil {
		return err
	}
	if len(req.IDs) == 0 {
		return errorf(http.StatusBadRequest, "pick at least one")
	}
	var size int64
	for _, id := range req.IDs {
		f, err := s.Store.ProblemFix(r.Context(), id)
		if err != nil {
			return fixError(err)
		}
		if f.State != store.FixWaiting {
			return errorf(http.StatusConflict, problems.Repair(f.Title)+" has been decided already; reload the page")
		}
		for _, ff := range f.Files {
			if ff.Role == store.FixAside {
				size += ff.Size
			}
		}
	}
	if req.Action == problems.DeleteAll && size != req.ExpectSize {
		return errorf(http.StatusConflict, "what's waiting changed since the page showed it; reload and check again")
	}
	if err := s.Problems.Decide(req.IDs, req.Action); err != nil {
		if errors.Is(err, problems.ErrBusy) {
			return errorf(http.StatusConflict, err.Error())
		}
		return errorf(http.StatusBadRequest, err.Error())
	}
	return s.problemFiles(w, r)
}

func (s *Server) lookForProblems(w http.ResponseWriter, r *http.Request) error {
	s.Problems.Look(r.Context())
	return s.problemFiles(w, r)
}

func (s *Server) fixProblems(w http.ResponseWriter, r *http.Request) error {
	var req struct {
		IDs  []string          `json:"ids"`
		Keep map[string]string `json:"keep"`
		// As picks another way to fix a problem: keep_one for parts.
		As map[string]string `json:"as"`
	}
	if err := readJSON(r, &req); err != nil {
		return err
	}
	if len(req.IDs) == 0 {
		return errorf(http.StatusBadRequest, "pick at least one problem to fix")
	}
	if err := s.Problems.Fix(req.IDs, req.Keep, req.As); err != nil {
		if errors.Is(err, problems.ErrNotFound) {
			return errorf(http.StatusConflict, err.Error())
		}
		return errorf(http.StatusBadRequest, err.Error())
	}
	return s.problemFiles(w, r)
}

func (s *Server) problemFixes(w http.ResponseWriter, r *http.Request) error {
	fixes, err := s.Store.ProblemFixes(r.Context(), 20)
	if err != nil {
		return err
	}
	return writeJSON(w, http.StatusOK, fixes)
}

func fixID(r *http.Request) (int64, error) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id <= 0 {
		return 0, errorf(http.StatusBadRequest, "that isn't a fix")
	}
	return id, nil
}

func fixError(err error) error {
	if errors.Is(err, store.ErrNotFound) {
		return errorf(http.StatusNotFound, "there's no such fix")
	}
	return errorf(http.StatusConflict, err.Error())
}

func (s *Server) putBackFix(w http.ResponseWriter, r *http.Request) error {
	id, err := fixID(r)
	if err != nil {
		return err
	}
	if err := problems.PutBack(r.Context(), s.Store, id); err != nil {
		return fixError(err)
	}
	s.Log.Info("problem files: put back", "fix", id)
	return s.problemFiles(w, r)
}

func (s *Server) deleteFixOriginals(w http.ResponseWriter, r *http.Request) error {
	id, err := fixID(r)
	if err != nil {
		return err
	}
	freed, err := problems.DeleteForGood(r.Context(), s.Store, id)
	if err != nil {
		return fixError(err)
	}
	if freed > 0 {
		s.Log.Info("problem files: deleted originals", "fix", id, "bytes", freed)
		s.Store.RecordJob(r.Context(), JobDeleteFiles, "Problem files", "done", "Deleted the originals of a fix, freeing "+library.Bytes(freed)+".")
	}
	return s.problemFiles(w, r)
}

// Rename files: the library's names put right by Plex's naming rules,
// planned for a look first. See problems.PlanRenames.

func (s *Server) renamePlan(w http.ResponseWriter, r *http.Request) error {
	plan, err := problems.PlanRenames(r.Context(), s.Store)
	if err != nil {
		return err
	}
	return writeJSON(w, http.StatusOK, plan)
}

func (s *Server) renameStatus(w http.ResponseWriter, r *http.Request) error {
	st := s.Problems.RenameStatus()
	ids := make([]int64, len(st.Fixes))
	for i, f := range st.Fixes {
		ids[i] = f.ID
	}
	n, err := s.Store.WaitingFixes(r.Context(), ids)
	if err != nil {
		return err
	}
	st.Waiting = n
	ps, _ := s.Problems.State()
	st.Deciding = ps.Deciding != nil
	return writeJSON(w, http.StatusOK, st)
}

// renameFiles renames the picked titles from the plan, in the background.
func (s *Server) renameFiles(w http.ResponseWriter, r *http.Request) error {
	var req struct {
		IDs []string `json:"ids"`
	}
	if err := readJSON(r, &req); err != nil {
		return err
	}
	if len(req.IDs) == 0 {
		return errorf(http.StatusBadRequest, "pick at least one title to rename")
	}
	st, err := s.Problems.Rename(r.Context(), req.IDs)
	if errors.Is(err, problems.ErrRenaming) {
		return errorf(http.StatusConflict, err.Error())
	}
	if err != nil {
		return err
	}
	return writeJSON(w, http.StatusAccepted, st)
}
