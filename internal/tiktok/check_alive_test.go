package tiktok

import (
	"context"
	"testing"
)

// The body keeps the shape webcast/room/check_alive returned on 2026-12-31.
// Its numeric room_id has 19 digits, more than a float64 can hold.
func TestCheckAliveBatchMatchesLongRoomID(t *testing.T) {
	const room = "7725232026286115592"
	for _, idText := range []string{`,"room_id_str":"` + room + `"`, ""} {
		api := withWebcastServer(t, `{"data":[{"alive":true,"room_id":`+room+idText+`},{"alive":false,"room_id":7725232026286115000}],"status_code":0}`)
		alive, err := api.CheckAliveBatch(context.Background(), []string{room, "7725232026286115000"}, 50)
		if err != nil || len(alive) != 1 || !alive[room] {
			t.Errorf("alive = %v, err = %v, want only %s", alive, err, room)
		}
	}
}

// An error reply says nothing about the rooms, so it must not read as offline.
func TestCheckAliveBatchErrorReply(t *testing.T) {
	api := withWebcastServer(t, `{"data":{"message":"try later"},"status_code":4003110}`)
	if alive, err := api.CheckAliveBatch(context.Background(), []string{"7"}, 50); err == nil {
		t.Errorf("alive = %v with no error, want an error", alive)
	}
}

func TestFirstAnyStringSkipsRoundedIDs(t *testing.T) {
	if got := firstAnyString(float64(7725232026286115592), "7725232026286115592"); got != "7725232026286115592" {
		t.Errorf("got %q, want the exact text ID", got)
	}
	if got := firstAnyString(float64(123)); got != "123" {
		t.Errorf("got %q, want 123", got)
	}
}
