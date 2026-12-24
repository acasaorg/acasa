-- name: SaveSample :exec
INSERT OR REPLACE INTO samples (
    seconds, at, cpu, temperature, memory_used, memory_total, disk_used, disk_total,
    disk_read, disk_written, network_received, network_sent
) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?);

-- name: DeleteSamplesOutside :exec
DELETE FROM samples WHERE seconds = ? AND (at < sqlc.arg(since) OR at > sqlc.arg(until));

-- name: ListSamples :many
SELECT
    CAST(at / sqlc.arg(step) * sqlc.arg(step) AS INTEGER) AS start,
    avg(cpu) AS cpu, avg(temperature) AS temperature, avg(memory_used) AS memory_used, avg(memory_total) AS memory_total,
    avg(disk_used) AS disk_used, avg(disk_total) AS disk_total, avg(disk_read) AS disk_read, avg(disk_written) AS disk_written,
    avg(network_received) AS network_received, avg(network_sent) AS network_sent
FROM samples
WHERE seconds = sqlc.arg(seconds) AND at >= sqlc.arg(since) AND at <= sqlc.arg(until)
GROUP BY start ORDER BY start;
