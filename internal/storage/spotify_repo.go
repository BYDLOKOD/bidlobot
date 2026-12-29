package storage

import (
	"strconv"

	bolt "go.etcd.io/bbolt"
)

var bktSpotifyTracks = []byte("spotify_tracks")

// SpotifyRepo keeps only the source message ID. Deleting the Telegram
// audio removes the bot's ability to copy it, even after a restart.
type SpotifyRepo struct {
	db *bolt.DB
}

func NewSpotifyRepo(db *bolt.DB) *SpotifyRepo {
	return &SpotifyRepo{db: db}
}

func (r *SpotifyRepo) SaveTrack(chatID int64, trackID string, messageID int) error {
	return r.db.Update(func(tx *bolt.Tx) error {
		chat, err := tx.Bucket(bktSpotifyTracks).CreateBucketIfNotExists(ChatKey(AbsChatID(chatID)))
		if err != nil {
			return err
		}
		return chat.Put([]byte(trackID), []byte(strconv.Itoa(messageID)))
	})
}

// ForgetTrack drops a deleted source unless a newer upload replaced it.
func (r *SpotifyRepo) ForgetTrack(chatID int64, trackID string, messageID int) error {
	return r.db.Update(func(tx *bolt.Tx) error {
		chat := tx.Bucket(bktSpotifyTracks).Bucket(ChatKey(AbsChatID(chatID)))
		if chat == nil || string(chat.Get([]byte(trackID))) != strconv.Itoa(messageID) {
			return nil
		}
		return chat.Delete([]byte(trackID))
	})
}

// FindTrack returns zero for a missing chat or track.
func (r *SpotifyRepo) FindTrack(chatID int64, trackID string) (int, error) {
	var messageID int
	err := r.db.View(func(tx *bolt.Tx) error {
		chat := tx.Bucket(bktSpotifyTracks).Bucket(ChatKey(AbsChatID(chatID)))
		if chat == nil {
			return nil
		}
		v := chat.Get([]byte(trackID))
		if v == nil {
			return nil
		}
		var err error
		messageID, err = strconv.Atoi(string(v))
		return err
	})
	return messageID, err
}
