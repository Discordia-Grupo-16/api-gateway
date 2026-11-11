package middleware

import (
	"encoding/json"
	"errors"
	"net/http"

	"github.com/Discordia-Grupo-16/api-gateway/internal/auth"
	"github.com/Discordia-Grupo-16/api-gateway/internal/observability"
	"github.com/Discordia-Grupo-16/api-gateway/internal/problem"
)

// ticketResponse is the body of POST /ws-ticket, wrapped in the usual
// {"data": ...} envelope.
type ticketResponse struct {
	Data ticketData `json:"data"`
}

type ticketData struct {
	Ticket    string `json:"ticket"`
	ExpiresIn int    `json:"expiresIn"`
}

// IssueTicket answers POST /ws-ticket. It must sit behind Authenticate: the
// ticket stands for the identity and the jti of the token that asked for it.
func IssueTicket(store auth.TicketStore) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		claims, ok := auth.FromContext(r.Context())
		if !ok {
			// Unreachable behind Authenticate; refusing is safer than minting a
			// ticket for nobody.
			unauthorized(w, r, "invalid_token", errors.New("no identity on the request"))
			return
		}

		ticket, err := store.Issue(r.Context(), auth.TicketIdentity{
			UserID: claims.Subject,
			Role:   claims.Role,
			JTI:    claims.ID,
		})
		if err != nil {
			logger := observability.Logger(r.Context())
			logger.Error().Err(err).Msg("issuing a websocket ticket failed")
			problem.ServiceUnavailable(w, r, "No pudimos preparar la conexión en tiempo real. Probá de nuevo en unos segundos.")
			return
		}

		// A ticket must never be cached by a browser or an intermediary.
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		if err := json.NewEncoder(w).Encode(ticketResponse{
			Data: ticketData{Ticket: ticket, ExpiresIn: int(auth.TicketTTL.Seconds())},
		}); err != nil {
			logger := observability.Logger(r.Context())
			logger.Error().Err(err).Msg("writing the websocket ticket response")
		}
	})
}

// RedeemTicket authenticates a WebSocket handshake with the one-use ticket in
// ?ticket=, and puts the identity it stood for in the request context, as
// Authenticate does for a JWT.
//
// A handshake without a ticket is refused: the access token in the URL is no
// longer accepted (SCRUM-150, ADR-0008), so no URL carries a credential.
//
// The ticket is consumed before anything else is checked, so a replay fails
// even when the session turned out to be revoked.
func RedeemTicket(store auth.TicketStore, checker auth.RevocationChecker) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			identity, err := store.Redeem(r.Context(), r.URL.Query().Get(auth.QueryTicketParam))
			if errors.Is(err, auth.ErrTicketInvalid) {
				unauthorized(w, r, "invalid_token", err)
				return
			}
			if err != nil {
				// Unlike the revocation list, this fails closed: without the
				// store there is no way to know who the ticket belongs to.
				logger := observability.Logger(r.Context())
				logger.Error().Err(err).Msg("redeeming a websocket ticket failed")
				problem.ServiceUnavailable(w, r, "No pudimos validar la conexión en tiempo real. Probá de nuevo en unos segundos.")
				return
			}

			// The session may have been revoked (logout, suspension, password
			// reset) in the seconds since the ticket was issued.
			if revoked(w, r, checker, identity.JTI) {
				return
			}

			claims := &auth.Claims{ID: identity.JTI, Subject: identity.UserID, Role: identity.Role}
			if identity.Role != "" {
				claims.Roles = []string{identity.Role}
			}
			next.ServeHTTP(w, r.WithContext(auth.WithClaims(r.Context(), claims)))
		})
	}
}
