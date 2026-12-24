-- Says that this file may be put aside and begun again. acasa.db never has it.
PRAGMA application_id = 1633903981;

-- One row is the average of a stretch of time. A value is NULL when the server
-- can't measure it.
CREATE TABLE samples (
    seconds INTEGER NOT NULL, -- how long the stretch is: 60 or 900
    at INTEGER NOT NULL, -- when it began, in seconds since 1970, in UTC
    cpu REAL, -- 0 to 100, for all cores together
    temperature REAL, -- of the processor, in °C
    memory_used REAL, -- in bytes
    memory_total REAL,
    disk_used REAL, -- of the disk with acasa's own data, in bytes
    disk_total REAL,
    disk_read REAL, -- of all disks, in bytes per second
    disk_written REAL,
    network_received REAL, -- of all network cards, in bytes per second
    network_sent REAL,
    PRIMARY KEY (seconds, at)
) STRICT, WITHOUT ROWID;
