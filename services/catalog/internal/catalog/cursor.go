package catalog

import (
	"encoding/base64"
	"encoding/json"
	"time"

	"github.com/google/uuid"
)

// cursor is the last row of the previous page. Both fields are needed because
// several events can start at the same time: (starts_at, id) is unique, starts_at is not.
type cursor struct {
	StartsAt time.Time `json:"s"`
	ID       uuid.UUID `json:"i"`
}

// encodeCursor makes the cursor opaque to clients, so we can change its contents later.
func encodeCursor(c cursor) string {
	b, _ := json.Marshal(c) // can't fail: fixed struct of time and UUID
	return base64.RawURLEncoding.EncodeToString(b)
}

func decodeCursor(s string) (cursor, error) {
	b, err := base64.RawURLEncoding.DecodeString(s)
	if err != nil {
		return cursor{}, ErrInvalidCursor
	}
	var c cursor
	if err := json.Unmarshal(b, &c); err != nil || c.ID == uuid.Nil || c.StartsAt.IsZero() {
		return cursor{}, ErrInvalidCursor
	}
	return c, nil
}
