# `package dcrpg`

The `dcrpg` package provides types and functions for manipulating PostgreSQL
tables, and storing blocks, transactions, inputs, and outputs.

## Supported Database Software

PostgreSQL 15+ is recommended (Debian 13 "Trixie" ships PostgreSQL 17). The
bulk of testing and performance optimization targets modern PostgreSQL on
SSD/NVMe storage.

## Performance and Bulk Loading

When performing a bulk data import, it is wise to first drop any existing
indexes and create them again after insertion is completed. Functions are
provided to create and drop the indexes.

PostgreSQL performance will be poor, particularly during bulk import, unless
synchronous transaction commits are disabled via `synchronous_commit = off`
in your PostgreSQL configuration (see
[postgresql-tuning.conf](postgresql-tuning.conf)). There are numerous
[PostgreSQL tuning settings](https://wiki.postgresql.org/wiki/Tuning_Your_PostgreSQL_Server),
and a quick baseline for your hardware can be generated with
[PGTune](https://pgtune.leopard.in.ua/). During [initial table
population](https://wiki.postgresql.org/wiki/Bulk_Loading_and_Restores), it is
also OK to turn off `full_page_writes`, and possibly `fsync`, but change those
options back after initial sync.

Especially during normal operation, it is important to set `autovacuum = on`.
For fast queries, it is critical to have regular table statistics collected by
the autovacuum process.
