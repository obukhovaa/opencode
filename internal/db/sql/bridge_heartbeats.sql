-- name: GetBridgeHeartbeat :one
SELECT *
FROM bridge_heartbeats
WHERE project_id  = ?
  AND channel     = ?
  AND identity_id = ?
  AND peer_id     = ?;

-- name: ListBridgeHeartbeats :many
SELECT *
FROM bridge_heartbeats
WHERE project_id = ?;

-- name: UpsertBridgeHeartbeat :exec
INSERT INTO bridge_heartbeats (
    project_id, channel, identity_id, peer_id, state, every_seconds, window_start, window_end, weekdays_only, model, agenda_file, next_beat_at, last_beat_at, last_status, last_error, reminded_at, updated_at
) VALUES (
    ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?
)
ON CONFLICT (project_id, channel, identity_id, peer_id) DO UPDATE SET
    state         = excluded.state,
    every_seconds = excluded.every_seconds,
    window_start  = excluded.window_start,
    window_end    = excluded.window_end,
    weekdays_only = excluded.weekdays_only,
    model         = excluded.model,
    agenda_file   = excluded.agenda_file,
    next_beat_at  = excluded.next_beat_at,
    last_beat_at  = excluded.last_beat_at,
    last_status   = excluded.last_status,
    last_error    = excluded.last_error,
    reminded_at   = excluded.reminded_at,
    updated_at    = excluded.updated_at;

-- name: ClaimBridgeHeartbeat :execrows
UPDATE bridge_heartbeats
SET next_beat_at = sqlc.narg(next_slot), updated_at = sqlc.arg(now_ms)
WHERE bridge_heartbeats.project_id = sqlc.arg(project_id)
  AND bridge_heartbeats.channel = sqlc.arg(channel)
  AND bridge_heartbeats.identity_id = sqlc.arg(identity_id)
  AND bridge_heartbeats.peer_id = sqlc.arg(peer_id)
  AND bridge_heartbeats.state = 'on'
  AND bridge_heartbeats.next_beat_at = sqlc.narg(due_slot)
  AND bridge_heartbeats.every_seconds IS sqlc.narg(every_seconds)
  AND bridge_heartbeats.window_start IS sqlc.narg(window_start)
  AND bridge_heartbeats.window_end IS sqlc.narg(window_end)
  AND bridge_heartbeats.weekdays_only = sqlc.arg(weekdays_only)
  AND bridge_heartbeats.model IS sqlc.narg(model)
  AND bridge_heartbeats.agenda_file IS sqlc.narg(agenda_file)
  AND EXISTS (
    SELECT 1 FROM bridge_sessions AS binding
    WHERE binding.project_id = bridge_heartbeats.project_id
      AND binding.channel = bridge_heartbeats.channel
      AND binding.identity_id = bridge_heartbeats.identity_id
      AND binding.peer_id = bridge_heartbeats.peer_id
      AND binding.session_id = sqlc.arg(session_id)
  );
