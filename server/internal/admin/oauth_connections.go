package admin

import "net/http"

func (a *App) oauthRevokeConnection(w http.ResponseWriter, r *http.Request) {
	if !oauthForm(w, r) {
		return
	}
	if _, ok := a.checkPost(w, r); !ok {
		return
	}
	id := r.PathValue("id")
	if !validOAuthSecret(id, 43, 43) {
		http.NotFound(w, r)
		return
	}
	if err := a.OAuth.RevokeConnection(r.Context(), id); err != nil {
		a.serverError(w, err)
		return
	}
	http.Redirect(w, r, "/", http.StatusSeeOther)
}
