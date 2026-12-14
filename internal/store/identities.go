package store

import "context"

// UserByIdentity returns the user linked to a single sign-on identity.
func (s *Store) UserByIdentity(ctx context.Context, issuer, subject string) (*User, error) {
	return scanUser(s.pool.QueryRow(ctx, `UPDATE user_identities i SET last_login_at = now() FROM users u
		WHERE i.issuer=$1 AND i.subject=$2 AND u.id = i.user_id RETURNING `+prefixed("u", userCols), issuer, subject))
}

// LinkIdentity links a single sign-on identity to a user (ErrConflict if
// the identity is linked already).
func (s *Store) LinkIdentity(ctx context.Context, issuer, subject, userID, email string) error {
	_, err := s.pool.Exec(ctx, `INSERT INTO user_identities (issuer, subject, user_id, email) VALUES ($1,$2,$3,$4)`, issuer, subject, userID, email)
	return mapErr(err)
}

// UsersByEmail returns the users with this email address (case-insensitive).
func (s *Store) UsersByEmail(ctx context.Context, email string) ([]*User, error) {
	rows, err := s.pool.Query(ctx, `SELECT `+userCols+` FROM users WHERE email <> '' AND lower(email) = lower($1)`, email)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*User
	for rows.Next() {
		u, err := scanUser(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, u)
	}
	return out, rows.Err()
}

// UserHasIdentity reports whether a user signs in with single sign-on.
func (s *Store) UserHasIdentity(ctx context.Context, userID string) (bool, error) {
	var b bool
	err := s.pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM user_identities WHERE user_id=$1)`, userID).Scan(&b)
	return b, err
}

// UsersWithIdentity returns the IDs of all users that have a single sign-on identity.
func (s *Store) UsersWithIdentity(ctx context.Context) (map[string]bool, error) {
	rows, err := s.pool.Query(ctx, `SELECT DISTINCT user_id FROM user_identities`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]bool{}
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		out[id] = true
	}
	return out, rows.Err()
}

// UserHasIdentityFrom reports whether a user has an identity of an issuer.
func (s *Store) UserHasIdentityFrom(ctx context.Context, userID, issuer string) (bool, error) {
	var b bool
	err := s.pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM user_identities WHERE user_id=$1 AND issuer=$2)`, userID, issuer).Scan(&b)
	return b, err
}
