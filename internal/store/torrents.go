package store

import (
	"context"
	"database/sql"
	"errors"
	"time"
)

// ProtocolTorrent is Download.Protocol for a torrent.
const ProtocolTorrent = "torrent"

// TorrentUsage is the data usage row torrents count under, beside the news
// servers', so the monthly data cap counts what they send and receive.
const TorrentUsage int64 = -2

// What a torrent is doing.
const (
	TorrentDownloading = "downloading" // fetching, or waiting to
	TorrentSeeding     = "seeding"     // sharing what it fetched
	TorrentDone        = "done"        // shared enough; its files are gone
)

// Torrent is a torrent Box Office downloads and seeds.
type Torrent struct {
	DownloadID int64         `json:"downloadId"`
	Name       string        `json:"name"`
	InfoHash   string        `json:"infoHash"`
	Magnet     string        `json:"-"`
	Folder     string        `json:"folder,omitempty"`
	Size       int64         `json:"size"`
	Indexer    string        `json:"indexer,omitempty"`
	Private    bool          `json:"private,omitempty"`
	State      string        `json:"state"`
	Uploaded   int64         `json:"uploaded"`
	Downloaded int64         `json:"downloaded"`
	MinRatio   float64       `json:"minRatio,omitempty"`
	MinSeed    time.Duration `json:"-"`
	Seeded     time.Duration `json:"-"`
	AddedAt    time.Time     `json:"addedAt"`
	FinishedAt time.Time     `json:"finishedAt,omitzero"`
}

const torrentCols = `download_id, name, info_hash, magnet, folder, size, indexer, private, state, uploaded, downloaded, min_ratio, min_seed_secs, seeded_secs, added_at, finished_at`

func scanTorrent(r interface{ Scan(...any) error }) (Torrent, error) {
	var t Torrent
	var minSeed, seeded, added, finished int64
	err := r.Scan(&t.DownloadID, &t.Name, &t.InfoHash, &t.Magnet, &t.Folder, &t.Size, &t.Indexer, &t.Private, &t.State,
		&t.Uploaded, &t.Downloaded, &t.MinRatio, &minSeed, &seeded, &added, &finished)
	if errors.Is(err, sql.ErrNoRows) {
		return t, ErrNotFound
	}
	t.MinSeed = time.Duration(minSeed) * time.Second
	t.Seeded = time.Duration(seeded) * time.Second
	t.AddedAt = time.Unix(added, 0).UTC()
	if finished > 0 {
		t.FinishedAt = time.Unix(finished, 0).UTC()
	}
	return t, err
}

// AddTorrent records a torrent for a download.
func (s *Store) AddTorrent(ctx context.Context, t Torrent) error {
	if t.State == "" {
		t.State = TorrentDownloading
	}
	_, err := s.exec(ctx, `INSERT INTO torrents (download_id, name, info_hash, magnet, folder, size, indexer, private, state, min_ratio, min_seed_secs, added_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		t.DownloadID, t.Name, t.InfoHash, t.Magnet, t.Folder, t.Size, t.Indexer, b2i(t.Private), t.State, t.MinRatio, int64(t.MinSeed/time.Second), now())
	return err
}

// TorrentFor is a download's torrent.
func (s *Store) TorrentFor(ctx context.Context, downloadID int64) (Torrent, error) {
	return scanTorrent(s.row(ctx, "SELECT "+torrentCols+" FROM torrents WHERE download_id = ?", downloadID))
}

// TorrentByHash is the torrent of that info hash still downloading or
// seeding, if any.
func (s *Store) TorrentByHash(ctx context.Context, hash string) (Torrent, error) {
	return scanTorrent(s.row(ctx, "SELECT "+torrentCols+" FROM torrents WHERE info_hash = ? AND state <> 'done'", hash))
}

// Torrents lists the torrents in a state, oldest first; every one when
// state is "".
func (s *Store) Torrents(ctx context.Context, state string) ([]Torrent, error) {
	q, args := "SELECT "+torrentCols+" FROM torrents", []any{}
	if state != "" {
		q += " WHERE state = ?"
		args = append(args, state)
	}
	rows, err := s.query(ctx, q+" ORDER BY added_at, download_id", args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Torrent{}
	for rows.Next() {
		t, err := scanTorrent(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

// SaveTorrent records what a torrent has learned and done: its name,
// size, folder, whether it's private, and the totals.
func (s *Store) SaveTorrent(ctx context.Context, t Torrent) error {
	_, err := s.exec(ctx, `UPDATE torrents SET name = ?, folder = ?, size = ?, private = ?, uploaded = ?, downloaded = ?, seeded_secs = ? WHERE download_id = ?`,
		t.Name, t.Folder, t.Size, b2i(t.Private), t.Uploaded, t.Downloaded, int64(t.Seeded/time.Second), t.DownloadID)
	return err
}

// SetTorrentState moves a torrent on; done stamps the time.
func (s *Store) SetTorrentState(ctx context.Context, downloadID int64, state string) error {
	fin := int64(0)
	if state == TorrentDone {
		fin = now()
	}
	_, err := s.exec(ctx, "UPDATE torrents SET state = ?, finished_at = ? WHERE download_id = ?", state, fin, downloadID)
	return err
}

// DeleteTorrent forgets a download's torrent.
func (s *Store) DeleteTorrent(ctx context.Context, downloadID int64) error {
	_, err := s.exec(ctx, "DELETE FROM torrents WHERE download_id = ?", downloadID)
	return err
}

// ForgetDoneTorrents forgets torrents that stopped seeding before t.
func (s *Store) ForgetDoneTorrents(ctx context.Context, before time.Time) error {
	_, err := s.exec(ctx, "DELETE FROM torrents WHERE state = 'done' AND finished_at < ?", before.Unix())
	return err
}
