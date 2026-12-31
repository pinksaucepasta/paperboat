package signin

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/pinksaucepasta/paperboat/server/internal/credentials"
	"github.com/pinksaucepasta/paperboat/server/internal/db"
	"github.com/pinksaucepasta/paperboat/server/internal/operatorauth"
	"github.com/pinksaucepasta/paperboat/server/internal/signinrules"
	"github.com/pinksaucepasta/paperboat/server/internal/transactionalmail"
)

// ProviderName is a provider as the sign-in page lists it.
type ProviderName struct {
	ID   string `json:"provider_id"`
	Name string `json:"name"`
}

// Options is what the sign-in page offers.
type Options struct {
	Password      bool           `json:"password"`
	Registrations string         `json:"registrations"`
	Providers     []ProviderName `json:"providers"`
	Mail          bool           `json:"mail"`
	Passkeys      bool           `json:"passkeys"`
}

func (s *Service) Options(ctx context.Context) (Options, error) {
	rules, err := signinrules.Read(ctx, s.Store.Pool())
	if err != nil {
		return Options{}, err
	}
	out := Options{Password: rules.Password, Registrations: rules.Registrations, Providers: []ProviderName{}, Passkeys: rules.Password && s.Passkeys != nil}
	if out.Mail, err = transactionalmail.On(ctx, s.Store.Pool()); err != nil {
		return Options{}, err
	}
	rows, err := s.Store.Pool().Query(ctx, `SELECT id,name FROM paperboat.sign_in_providers WHERE enabled ORDER BY name,id LIMIT $1`, maxProviders)
	if err != nil {
		return Options{}, err
	}
	defer rows.Close()
	for rows.Next() {
		var p ProviderName
		if err = rows.Scan(&p.ID, &p.Name); err != nil {
			return Options{}, err
		}
		out.Providers = append(out.Providers, p)
	}
	return out, rows.Err()
}

// Methods is how a person can sign in.
type Methods struct {
	Password     bool              `json:"password"`
	SecondFactor Factor            `json:"second_factor"`
	Providers    []ConnectedMethod `json:"providers"`
}

type Factor struct {
	On                bool `json:"on"`
	Required          bool `json:"required"`
	RecoveryCodesLeft int  `json:"recovery_codes_left"`
}

type ConnectedMethod struct {
	ProviderName
	Email       string    `json:"email,omitempty"`
	ConnectedAt time.Time `json:"connected_at"`
}

func (s *Service) Methods(ctx context.Context, userID string) (out Methods, err error) {
	err = s.Store.InTx(ctx, func(ctx context.Context, tx *db.Tx) error {
		out = Methods{Providers: []ConnectedMethod{}}
		rules, err := signinrules.Read(ctx, tx)
		if err != nil {
			return err
		}
		if err = tx.QueryRow(ctx, `SELECT $2::boolean AND password_hash IS NOT NULL FROM user_credentials WHERE user_id=$1`, userID, rules.Password).Scan(&out.Password); err != nil {
			return err
		}
		if out.SecondFactor.On, err = credentials.People.Enrolled(ctx, tx, userID); err != nil {
			return err
		}
		if out.SecondFactor.Required, err = factorRequiredTx(ctx, tx, userID); err != nil {
			return err
		}
		if out.SecondFactor.RecoveryCodesLeft, err = credentials.People.RecoveryLeft(ctx, tx, userID); err != nil {
			return err
		}
		rows, err := tx.Query(ctx, `SELECT p.id,p.name,i.email,i.created_at FROM user_identities i JOIN sign_in_providers p ON i.provider='oidc:'||p.id WHERE i.user_id=$1 ORDER BY p.name,p.id`, userID)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var m ConnectedMethod
			if err = rows.Scan(&m.ID, &m.Name, &m.Email, &m.ConnectedAt); err != nil {
				return err
			}
			out.Providers = append(out.Providers, m)
		}
		return rows.Err()
	})
	return out, err
}

// Disconnect ends signing in with a provider, unless nothing would be left to sign in with.
func (s *Service) Disconnect(ctx context.Context, userID, providerID string) error {
	return s.Store.InTx(ctx, func(ctx context.Context, tx *db.Tx) error {
		rules, err := signinrules.Read(ctx, tx)
		if err != nil {
			return err
		}
		var name string
		var password, other bool
		err = tx.QueryRow(ctx, `SELECT p.name,(SELECT password_hash IS NOT NULL FROM user_credentials WHERE user_id=$1),
 EXISTS(SELECT 1 FROM user_identities o JOIN sign_in_providers q ON o.provider='oidc:'||q.id AND q.enabled AND q.id<>p.id WHERE o.user_id=$1)
 FROM user_identities i JOIN sign_in_providers p ON i.provider='oidc:'||p.id WHERE i.user_id=$1 AND p.id=$2`, userID, providerID).Scan(&name, &password, &other)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrNotFound
		}
		if err != nil {
			return err
		}
		if !other && !(password && rules.Password) {
			return ErrLastMethod
		}
		if _, err = tx.Exec(ctx, `DELETE FROM user_identities WHERE user_id=$1 AND provider='oidc:'||$2`, userID, providerID); err != nil {
			return err
		}
		if err = s.eventTx(ctx, tx, userID, "user.provider_disconnected", map[string]any{"provider": name}); err != nil {
			return err
		}
		return s.NoticeTx(ctx, tx, userID, "A way to sign in was disconnected")
	})
}

// EndSignIn signs the person out in one place.
func (s *Service) EndSignIn(ctx context.Context, userID, id string) error {
	var found bool
	err := s.Store.InTx(ctx, func(ctx context.Context, tx *db.Tx) (err error) {
		found, err = s.Devices.EndSignInTx(ctx, tx, userID, id)
		return err
	})
	if err == nil && !found {
		return ErrNotFound
	}
	return err
}

// EndSignInGroup signs the person out of every non-current session sharing the client label of id.
func (s *Service) EndSignInGroup(ctx context.Context, userID, keep, id string) error {
	var found bool
	err := s.Store.InTx(ctx, func(ctx context.Context, tx *db.Tx) (err error) {
		found, err = s.Devices.EndSignInGroupTx(ctx, tx, userID, keep, id)
		return err
	})
	if err == nil && !found {
		return ErrNotFound
	}
	return err
}

// EndOtherSignIns signs the person out everywhere but here.
func (s *Service) EndOtherSignIns(ctx context.Context, userID, sessionID string) error {
	return s.Store.InTx(ctx, func(ctx context.Context, tx *db.Tx) error {
		ended, err := s.Devices.EndSignInsTx(ctx, tx, userID, sessionID)
		if err != nil {
			return err
		}
		if err := operatorauth.EndSessionsTx(ctx, tx, userID); err != nil {
			return err
		}
		return s.eventTx(ctx, tx, userID, "user.signed_out_elsewhere", map[string]any{"count": ended})
	})
}
