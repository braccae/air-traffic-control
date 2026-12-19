package auth

import (
	"context"
	"log"
	"net/http"
	"strings"
	"time"
)

// localUserView is the API representation of a local account. The password
// hash is never included.
type localUserView struct {
	Username    string `json:"username"`
	DisplayName string `json:"displayName,omitempty"`
	Role        Role   `json:"role"`
	CreatedAt   string `json:"createdAt"`
	UpdatedAt   string `json:"updatedAt"`
}

func userViewFrom(u LocalUser) localUserView {
	return localUserView{
		Username:    u.Username,
		DisplayName: u.DisplayName,
		Role:        u.Role,
		CreatedAt:   u.CreatedAt.UTC().Format(time.RFC3339),
		UpdatedAt:   u.UpdatedAt.UTC().Format(time.RFC3339),
	}
}

// requireAdmin is a defence in depth check: the middleware already enforces
// the policy, but a handler mounted without it must still fail closed.
func requireAdmin(w http.ResponseWriter, r *http.Request) (Principal, bool) {
	p, ok := PrincipalFromContext(r.Context())
	if !ok || !p.Role.AtLeast(RoleAdmin) {
		writeAPIError(w, http.StatusForbidden, "forbidden: admin role required")
		return Principal{}, false
	}
	return p, true
}

// countAdminUsers returns how many local admin accounts exist.
func (a *API) countAdminUsers(ctx context.Context) (int, error) {
	users, err := a.users.ListUsers(ctx)
	if err != nil {
		return 0, err
	}
	n := 0
	for _, u := range users {
		if u.Role == RoleAdmin {
			n++
		}
	}
	return n, nil
}

// handleUsers implements GET and POST /api/auth/users.
func (a *API) handleUsers(w http.ResponseWriter, r *http.Request) {
	if _, ok := requireAdmin(w, r); !ok {
		return
	}
	switch r.Method {
	case http.MethodGet:
		users, err := a.users.ListUsers(r.Context())
		if err != nil {
			log.Printf("auth: list local users failed: %v", err)
			writeAPIError(w, http.StatusInternalServerError, "could not list users")
			return
		}
		views := make([]localUserView, 0, len(users))
		for _, u := range users {
			views = append(views, userViewFrom(u))
		}
		writeJSON(w, http.StatusOK, views)

	case http.MethodPost:
		var body struct {
			Username    string `json:"username"`
			Password    string `json:"password"`
			Role        string `json:"role"`
			DisplayName string `json:"displayName"`
		}
		if err := decodeJSONBody(r, &body); err != nil {
			writeAPIError(w, http.StatusBadRequest, "invalid request body")
			return
		}
		username := normalizeUsername(body.Username)
		if !usernamePattern.MatchString(username) {
			writeAPIError(w, http.StatusBadRequest, "username must be 2-32 characters: lowercase letters, digits, dot, dash or underscore")
			return
		}
		if err := ValidatePassword(body.Password); err != nil {
			writeAPIError(w, http.StatusBadRequest, err.Error())
			return
		}
		role := NormalizeRole(body.Role, RoleViewer)
		if _, found, err := a.users.GetUser(r.Context(), username); err != nil {
			writeAPIError(w, http.StatusInternalServerError, "could not read users")
			return
		} else if found {
			writeAPIError(w, http.StatusConflict, "a user with that name already exists")
			return
		}
		hash, err := a.hashPassword(body.Password)
		if err != nil {
			writeAPIError(w, http.StatusInternalServerError, "could not create the user")
			return
		}
		now := a.now()
		user := LocalUser{
			Username:     username,
			PasswordHash: hash,
			Role:         role,
			DisplayName:  strings.TrimSpace(body.DisplayName),
			CreatedAt:    now,
			UpdatedAt:    now,
		}
		if err := a.users.UpsertUser(r.Context(), user); err != nil {
			log.Printf("auth: create local user failed: %v", err)
			writeAPIError(w, http.StatusInternalServerError, "could not create the user")
			return
		}
		writeJSON(w, http.StatusCreated, userViewFrom(user))

	default:
		writeAPIError(w, http.StatusMethodNotAllowed, "method not allowed")
	}
}

// handleUserRoutes implements PUT and DELETE /api/auth/users/{username}.
func (a *API) handleUserRoutes(w http.ResponseWriter, r *http.Request) {
	if _, ok := requireAdmin(w, r); !ok {
		return
	}
	username := normalizeUsername(strings.TrimPrefix(r.URL.Path, "/api/auth/users/"))
	if username == "" || strings.Contains(username, "/") {
		writeAPIError(w, http.StatusNotFound, "user not found")
		return
	}

	existing, found, err := a.users.GetUser(r.Context(), username)
	if err != nil {
		writeAPIError(w, http.StatusInternalServerError, "could not read users")
		return
	}
	if !found {
		writeAPIError(w, http.StatusNotFound, "user not found")
		return
	}

	switch r.Method {
	case http.MethodPut:
		var body struct {
			Password    *string `json:"password"`
			Role        *string `json:"role"`
			DisplayName *string `json:"displayName"`
		}
		if err := decodeJSONBody(r, &body); err != nil {
			writeAPIError(w, http.StatusBadRequest, "invalid request body")
			return
		}
		if body.Role != nil {
			role, ok := ParseRole(*body.Role)
			if !ok {
				writeAPIError(w, http.StatusBadRequest, "role must be admin, operator or viewer")
				return
			}
			if existing.Role == RoleAdmin && role != RoleAdmin {
				if n, err := a.countAdminUsers(r.Context()); err == nil && n <= 1 {
					writeAPIError(w, http.StatusConflict, "cannot demote the last local admin")
					return
				}
			}
			existing.Role = role
		}
		if body.DisplayName != nil {
			existing.DisplayName = strings.TrimSpace(*body.DisplayName)
		}
		if body.Password != nil && *body.Password != "" {
			if err := ValidatePassword(*body.Password); err != nil {
				writeAPIError(w, http.StatusBadRequest, err.Error())
				return
			}
			hash, err := a.hashPassword(*body.Password)
			if err != nil {
				writeAPIError(w, http.StatusInternalServerError, "could not update the user")
				return
			}
			existing.PasswordHash = hash
			// A password change invalidates other sessions for that user.
			if _, err := a.sessions.DeleteSessionsForUser(r.Context(), username); err != nil {
				log.Printf("auth: revoke sessions failed: %v", err)
			}
		}
		existing.UpdatedAt = a.now()
		if err := a.users.UpsertUser(r.Context(), existing); err != nil {
			log.Printf("auth: update local user failed: %v", err)
			writeAPIError(w, http.StatusInternalServerError, "could not update the user")
			return
		}
		writeJSON(w, http.StatusOK, userViewFrom(existing))

	case http.MethodDelete:
		if existing.Role == RoleAdmin {
			if n, err := a.countAdminUsers(r.Context()); err == nil && n <= 1 {
				writeAPIError(w, http.StatusConflict, "cannot delete the last local admin")
				return
			}
		}
		if err := a.users.DeleteUser(r.Context(), username); err != nil {
			log.Printf("auth: delete local user failed: %v", err)
			writeAPIError(w, http.StatusInternalServerError, "could not delete the user")
			return
		}
		if _, err := a.sessions.DeleteSessionsForUser(r.Context(), username); err != nil {
			log.Printf("auth: revoke sessions failed: %v", err)
		}
		writeJSON(w, http.StatusOK, map[string]any{"success": true})

	default:
		writeAPIError(w, http.StatusMethodNotAllowed, "method not allowed")
	}
}

// handleChangePassword implements POST /api/auth/password for local users.
func (a *API) handleChangePassword(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeAPIError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	p, ok := PrincipalFromContext(r.Context())
	if !ok {
		writeAPIError(w, http.StatusUnauthorized, "authentication required")
		return
	}
	if p.Method != MethodLocal {
		writeAPIError(w, http.StatusBadRequest, "password change is only available for local accounts")
		return
	}
	var body struct {
		CurrentPassword string `json:"currentPassword"`
		NewPassword     string `json:"newPassword"`
	}
	if err := decodeJSONBody(r, &body); err != nil {
		writeAPIError(w, http.StatusBadRequest, "invalid request body")
		return
	}
	user, found, err := a.users.GetUser(r.Context(), p.Username)
	if err != nil || !found {
		writeAPIError(w, http.StatusNotFound, "local account not found")
		return
	}
	if !a.checkPassword(user.PasswordHash, body.CurrentPassword) {
		writeAPIError(w, http.StatusUnauthorized, "current password is incorrect")
		return
	}
	if err := ValidatePassword(body.NewPassword); err != nil {
		writeAPIError(w, http.StatusBadRequest, err.Error())
		return
	}
	hash, err := a.hashPassword(body.NewPassword)
	if err != nil {
		writeAPIError(w, http.StatusInternalServerError, "could not update the password")
		return
	}
	user.PasswordHash = hash
	user.UpdatedAt = a.now()
	if err := a.users.UpsertUser(r.Context(), user); err != nil {
		writeAPIError(w, http.StatusInternalServerError, "could not update the password")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"success": true})
}
