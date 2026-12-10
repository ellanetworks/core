// SPDX-FileCopyrightText: Ella Networks Inc.
// SPDX-License-Identifier: BUSL-1.1

package server

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"time"

	"github.com/ellanetworks/core/internal/db"
	"github.com/ellanetworks/core/internal/encryption"
	"github.com/ellanetworks/core/internal/logger"
	"github.com/golang-jwt/jwt/v5"
	"go.uber.org/zap"
	"golang.org/x/crypto/bcrypt"
)

const (
	AccessTokenDuration    = 15 * time.Minute    // short-lived
	SessionTokenDuration   = 30 * 24 * time.Hour // long-lived
	SessionTokenCookieName = "session_token"
	TokenLength            = 32 // Bytes
	MaxSessionsPerUser     = 10 // Maximum number of concurrent sessions per user
	LoginRateLimit         = 20 // Maximum login attempts per IP per window
	LoginRateWindow        = 1 * time.Minute
	LookupTokenRateLimit   = 60 // Maximum token lookups per IP per window
	LookupTokenRateWindow  = 1 * time.Minute
)

type LoginParams struct {
	Email    string `json:"email"`
	Password string `json:"password"`
}

type LoginResponse struct {
	Message string `json:"message"`
	Token   string `json:"token"`
}

type RefreshResponse struct {
	Token string `json:"token"`
}

type LogoutResponse struct {
	RedirectURL string `json:"redirect_url"`
}

type LookupTokenResponse struct {
	Valid bool `json:"valid"`
}

const (
	LoginAction  = "auth_login"
	LogoutAction = "auth_logout"
)

var (
	errNoPassword           = errors.New("the user has no password")
	errJWTSecretUnavailable = fmt.Errorf("the JWT secret is unavailable: %w", encryption.ErrLocked)
)

// dummyLoginHash is verified against the supplied password when the account
// does not exist, so login spends bcrypt time on both the known- and
// unknown-email paths and its latency cannot be used to enumerate users. Its
// cost must track the cost used to hash real passwords (bcrypt.DefaultCost).
const dummyLoginHash = "$2a$10$jykEIP5jViP21mTuOKjAlegCTonE79QJoB5DKodMZY0gWtYXaOR.C" // #nosec: G101

// Helper function to generate a JWT
func generateJWT(dbInstance *db.Database, id string, email string, roleID RoleID, sessionID string, jwtSecret []byte) (string, error) {
	if len(jwtSecret) == 0 {
		return "", errJWTSecretUnavailable
	}

	now := time.Now()
	token := jwt.NewWithClaims(jwt.SigningMethodHS256, claims{
		ID:        id,
		Email:     email,
		RoleID:    roleID,
		SessionID: sessionID,
		Index:     dbInstance.AppliedIndex(),
		RegisteredClaims: jwt.RegisteredClaims{
			IssuedAt:  jwt.NewNumericDate(now),
			ExpiresAt: jwt.NewNumericDate(now.Add(AccessTokenDuration)),
		},
	})

	tokenString, err := token.SignedString(jwtSecret)
	if err != nil {
		return "", err
	}

	return tokenString, nil
}

// clearSessionCookie instructs the browser to delete the session cookie.
func clearSessionCookie(w http.ResponseWriter, secureCookie bool) {
	http.SetCookie(w, &http.Cookie{ // #nosec G124 -- Secure follows the server's TLS configuration
		Name:     SessionTokenCookieName,
		Value:    "",
		Path:     "/",
		Expires:  time.Unix(0, 0),
		MaxAge:   -1,
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
		Secure:   secureCookie,
	})
}

func signingUnavailable(jwtSecret *JWTSecret, enc EncryptionNode) bool {
	if enc != nil && enc.Status().Locked {
		return true
	}

	return len(jwtSecret.Get()) == 0
}

func Refresh(dbInstance *db.Database, jwtSecret *JWTSecret, enc EncryptionNode, secureCookie bool) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if signingUnavailable(jwtSecret, enc) {
			writeError(r.Context(), w, http.StatusServiceUnavailable, "Internal Error", errJWTSecretUnavailable, logger.APILog)
			return
		}

		cookie, err := r.Cookie(SessionTokenCookieName)
		if err != nil {
			writeError(r.Context(), w, http.StatusUnauthorized, "No session token", err, logger.APILog)
			return
		}

		rawToken, err := base64.URLEncoding.DecodeString(cookie.Value)
		if err != nil {
			clearSessionCookie(w, secureCookie)
			writeError(r.Context(), w, http.StatusUnauthorized, "Invalid token encoding", err, logger.APILog)

			return
		}

		if len(rawToken) != TokenLength {
			clearSessionCookie(w, secureCookie)
			writeError(r.Context(), w, http.StatusUnauthorized, "Invalid token length", fmt.Errorf("token must be %d bytes", TokenLength), logger.APILog)

			return
		}

		hashed := sha256.Sum256(rawToken)

		session, err := awaitSessionByTokenHash(r.Context(), dbInstance, hashed[:])
		if err != nil {
			clearSessionCookie(w, secureCookie)
			writeError(r.Context(), w, http.StatusUnauthorized, "Invalid session token", err, logger.APILog)

			return
		}

		expiresAt := time.Unix(session.ExpiresAt, 0)

		if time.Now().After(expiresAt) {
			err = dbInstance.DeleteSessionByTokenHash(r.Context(), hashed[:])
			if err != nil {
				logger.APILog.Error("Error deleting expired session", zap.Error(err))
			}

			clearSessionCookie(w, secureCookie)
			writeError(r.Context(), w, http.StatusUnauthorized, "Session expired", errors.New("session expired"), logger.APILog)

			return
		}

		user, err := dbInstance.GetUserByID(r.Context(), session.UserID)
		if err != nil {
			if errors.Is(err, db.ErrNotFound) {
				clearSessionCookie(w, secureCookie)
				writeError(r.Context(), w, http.StatusUnauthorized, "Invalid session user", nil, logger.APILog)

				return
			}

			writeError(r.Context(), w, http.StatusInternalServerError, "Internal Error", err, logger.APILog)

			return
		}

		token, err := generateJWT(dbInstance, user.ID, user.Email, RoleID(user.RoleID), session.ID, jwtSecret.Get())
		if err != nil {
			writeError(r.Context(), w, http.StatusInternalServerError, "Internal Error", err, logger.APILog)
			return
		}

		resp := RefreshResponse{Token: token}

		writeResponse(r.Context(), w, resp, http.StatusOK, logger.APILog)
	})
}

func awaitSessionByTokenHash(ctx context.Context, dbInstance *db.Database, tokenHash []byte) (*db.Session, error) {
	session, err := dbInstance.GetSessionByTokenHash(ctx, tokenHash)
	if !errors.Is(err, db.ErrNotFound) || !dbInstance.ClusterEnabled() || dbInstance.IsLeader() {
		return session, err
	}

	deadline := time.Now().Add(sessionCatchUpTimeout)

	for time.Now().Before(deadline) {
		select {
		case <-ctx.Done():
			return nil, err
		case <-time.After(sessionCatchUpPoll):
		}

		session, err = dbInstance.GetSessionByTokenHash(ctx, tokenHash)
		if !errors.Is(err, db.ErrNotFound) {
			return session, err
		}
	}

	return nil, err
}

func Login(dbInstance *db.Database, jwtSecret *JWTSecret, enc EncryptionNode, secureCookie bool, loginLimiter *ipRateLimiter) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		clientIP := getClientIP(r)

		if !loginLimiter.allow(clientIP) {
			w.Header().Set("Retry-After", "60")
			writeError(r.Context(), w, http.StatusTooManyRequests, "Too many login attempts. Please try again later.", fmt.Errorf("rate limit exceeded for IP %s", clientIP), logger.APILog)

			return
		}

		var success bool

		defer func() {
			trackAuthAttempt("login", success)
		}()

		var loginParams LoginParams

		if err := json.NewDecoder(r.Body).Decode(&loginParams); err != nil {
			writeError(r.Context(), w, http.StatusBadRequest, "Invalid JSON format", err, logger.APILog)
			return
		}

		if loginParams.Email == "" {
			writeError(r.Context(), w, http.StatusBadRequest, "Email is required", fmt.Errorf("email is missing"), logger.APILog)
			return
		}

		if len(loginParams.Email) > maxEmailBytes {
			writeError(r.Context(), w, http.StatusBadRequest, "Invalid email format", fmt.Errorf("email is longer than %d bytes", maxEmailBytes), logger.APILog)
			return
		}

		if loginParams.Password == "" {
			writeError(r.Context(), w, http.StatusBadRequest, "Password is required", fmt.Errorf("password is missing"), logger.APILog)
			return
		}

		user, err := dbInstance.GetUser(r.Context(), loginParams.Email)
		if err == nil && user.HashedPassword == "" {
			err = errNoPassword
		}

		if err != nil {
			_ = bcrypt.CompareHashAndPassword([]byte(dummyLoginHash), []byte(loginParams.Password))

			logger.LogAuditEvent(
				r.Context(),
				LoginAction,
				loginParams.Email,
				getClientIP(r),
				"User failed to log in",
			)
			writeError(r.Context(), w, http.StatusUnauthorized, "The email or password is incorrect. Try again.", err, logger.APILog)

			return
		}

		if len(loginParams.Password) > maxPasswordBytes || bcrypt.CompareHashAndPassword([]byte(user.HashedPassword), []byte(loginParams.Password)) != nil {
			logger.LogAuditEvent(
				r.Context(),
				LoginAction,
				user.Email,
				getClientIP(r),
				"User failed to log in",
			)
			writeError(r.Context(), w, http.StatusUnauthorized, "The email or password is incorrect. Try again.", fmt.Errorf("password mismatch"), logger.APILog)

			return
		}

		if signingUnavailable(jwtSecret, enc) {
			writeError(r.Context(), w, http.StatusServiceUnavailable, "Internal Error", errJWTSecretUnavailable, logger.APILog)
			return
		}

		sessionID, err := createSessionAndSetCookie(r.Context(), dbInstance, user.ID, secureCookie, w)
		if err != nil {
			writeError(r.Context(), w, http.StatusInternalServerError, "Internal Error", err, logger.APILog)
			return
		}

		token, err := generateJWT(dbInstance, user.ID, user.Email, RoleID(user.RoleID), sessionID, jwtSecret.Get())
		if err != nil {
			writeError(r.Context(), w, http.StatusInternalServerError, "Internal Error", err, logger.APILog)
			return
		}

		success = true

		writeResponse(r.Context(), w, LoginResponse{Message: "Login successful", Token: token}, http.StatusOK, logger.APILog)

		logger.LogAuditEvent(
			r.Context(),
			LoginAction,
			user.Email,
			getClientIP(r),
			"User logged in successfully",
		)
	})
}

func createSessionAndSetCookie(ctx context.Context, dbInstance *db.Database, userID string, secureCookie bool, w http.ResponseWriter) (string, error) {
	// Enforce session limit per user to prevent database bloat
	sessionCount, err := dbInstance.CountSessionsByUser(ctx, userID)
	if err != nil {
		return "", fmt.Errorf("couldn't count user sessions: %w", err)
	}

	if sessionCount >= MaxSessionsPerUser {
		// Delete oldest session to make room for the new one
		err = dbInstance.DeleteOldestSessions(ctx, userID, 1)
		if err != nil {
			return "", fmt.Errorf("couldn't delete oldest session: %w", err)
		}
	}

	rawToken, tokenHash, err := newSessionToken()
	if err != nil {
		return "", err
	}

	expiresAt := time.Now().Add(SessionTokenDuration)

	session := &db.Session{
		UserID:    userID,
		TokenHash: tokenHash,
		CreatedAt: time.Now().Unix(),
		ExpiresAt: expiresAt.Unix(),
	}

	if err = dbInstance.CreateSession(ctx, session); err != nil {
		return "", fmt.Errorf("couldn't create session: %w", err)
	}

	setSessionCookie(w, rawToken, expiresAt, secureCookie)

	return session.ID, nil
}

func newSessionToken() ([]byte, []byte, error) {
	rawToken := make([]byte, TokenLength)

	n, err := rand.Read(rawToken)
	if err != nil {
		return nil, nil, fmt.Errorf("couldn't create random token: %w", err)
	}

	if n != TokenLength {
		return nil, nil, fmt.Errorf("rand.Read returned insufficient bytes: got %d, expected %d", n, TokenLength)
	}

	tokenHash := sha256.Sum256(rawToken)

	return rawToken, tokenHash[:], nil
}

func setSessionCookie(w http.ResponseWriter, rawToken []byte, expiresAt time.Time, secureCookie bool) {
	http.SetCookie(w, &http.Cookie{ // #nosec G124 -- Secure follows the server's TLS configuration
		Name:     SessionTokenCookieName,
		Value:    base64.URLEncoding.EncodeToString(rawToken),
		Path:     "/",
		HttpOnly: true,
		Secure:   secureCookie,
		SameSite: http.SameSiteLaxMode,
		Expires:  expiresAt,
	})
}

func LookupToken(dbInstance *db.Database, jwtSecret *JWTSecret) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") == "" {
			writeError(r.Context(), w, http.StatusBadRequest, "Authorization header is required",
				errors.New("missing Authorization header"), logger.APILog)

			return
		}

		_, _, _, err := authenticateRequest(r, jwtSecret, dbInstance)
		lookupTokenResponse := LookupTokenResponse{Valid: err == nil}

		writeResponse(r.Context(), w, lookupTokenResponse, http.StatusOK, logger.APILog)
	})
}

func Logout(dbInstance *db.Database, oidcSettings OIDCSettings, secureCookie bool) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var userEmail, redirectURL string

		cookie, err := r.Cookie(SessionTokenCookieName)
		if err == nil && cookie.Value != "" {
			if raw, decErr := base64.URLEncoding.DecodeString(cookie.Value); decErr == nil && len(raw) == TokenLength {
				hashed := sha256.Sum256(raw)

				// Retrieve session and user info for audit logging before deleting
				session, getErr := dbInstance.GetSessionByTokenHash(r.Context(), hashed[:])
				if getErr == nil {
					user, userErr := dbInstance.GetUserByID(r.Context(), session.UserID)
					if userErr == nil {
						userEmail = user.Email
					}

					if session.Method == db.SessionOIDC {
						if c, err := oidcSettings.Client(r.Context(), time.Now); err == nil {
							redirectURL = c.LogoutURL()
						}
					}
				}

				err = dbInstance.DeleteSessionByTokenHash(r.Context(), hashed[:])
				if err != nil {
					logger.APILog.Error("Error deleting session during logout", zap.Error(err))
				}

				// Log audit event if we successfully retrieved user info
				if userEmail != "" {
					logger.LogAuditEvent(
						r.Context(),
						LogoutAction,
						userEmail,
						getClientIP(r),
						"User logged out",
					)
				}
			}
		}

		clearSessionCookie(w, secureCookie)

		if redirectURL != "" {
			writeResponse(r.Context(), w, LogoutResponse{RedirectURL: redirectURL}, http.StatusOK, logger.APILog)
			return
		}

		w.WriteHeader(http.StatusNoContent)
	})
}

func sessionFromCookie(r *http.Request, dbInstance *db.Database) (*db.Session, error) {
	cookie, err := r.Cookie(SessionTokenCookieName)
	if err != nil {
		return nil, err
	}

	raw, err := base64.URLEncoding.DecodeString(cookie.Value)
	if err != nil || len(raw) != TokenLength {
		return nil, errors.New("invalid session token")
	}

	hashed := sha256.Sum256(raw)

	s, err := awaitSessionByTokenHash(r.Context(), dbInstance, hashed[:])
	if err != nil {
		return nil, err
	}

	if time.Now().Unix() >= s.ExpiresAt {
		return nil, errors.New("session expired")
	}

	return s, nil
}
