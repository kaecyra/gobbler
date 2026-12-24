package shopping

import (
	"errors"
	"fmt"
	"net/http"

	apishop "github.com/kaecyra/gobbler/internal/api/shopping"
	"github.com/kaecyra/gobbler/internal/web/layout"
)

// The rail's actions on a list as a whole: rename it, untick everything on it,
// and delete it.

func (h *handler) rename(w http.ResponseWriter, r *http.Request) {
	id, err := listID(r)
	if err != nil {
		fail(w, r, err)
		return
	}
	if !parseForm(w, r) {
		return
	}
	err = h.Shop.RenameList(r.Context(), callerOf(r.Context()), id, r.PostForm.Get("name"))
	if errors.Is(err, apishop.ErrInvalid) {
		h.renderBuild(w, r, id, http.StatusBadRequest, msgName)
		return
	}
	if err != nil {
		fail(w, r, fmt.Errorf("rename list %d: %w", id, err))
		return
	}
	back(w, r, id, "")
}

func (h *handler) untick(w http.ResponseWriter, r *http.Request) {
	id, err := listID(r)
	if err != nil {
		fail(w, r, err)
		return
	}
	if err := h.Shop.ClearChecks(r.Context(), callerOf(r.Context()), id); err != nil {
		fail(w, r, fmt.Errorf("untick list %d: %w", id, err))
		return
	}
	back(w, r, id, "")
}

// confirmDelete asks before a list is deleted, since a deleted list cannot be
// brought back.
func (h *handler) confirmDelete(w http.ResponseWriter, r *http.Request) {
	id, err := listID(r)
	if err != nil {
		fail(w, r, err)
		return
	}
	info, err := h.Shop.GetList(r.Context(), callerOf(r.Context()), id)
	if err != nil {
		fail(w, r, fmt.Errorf("get list %d: %w", id, err))
		return
	}
	group, err := groupOf(r)
	if err != nil {
		fail(w, r, err)
		return
	}
	layout.Render(w, r, http.StatusOK, deletePage(info, group))
}

func (h *handler) deleteList(w http.ResponseWriter, r *http.Request) {
	id, err := listID(r)
	if err != nil {
		fail(w, r, err)
		return
	}
	if err := h.Shop.DeleteList(r.Context(), callerOf(r.Context()), id); err != nil {
		fail(w, r, fmt.Errorf("delete list %d: %w", id, err))
		return
	}
	http.Redirect(w, r, Pattern, http.StatusSeeOther)
}
