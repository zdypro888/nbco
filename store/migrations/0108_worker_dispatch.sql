-- Hold the next dispatch without changing business state or retry accounting.
-- Existing and direct runs remain eligible under the original claim rules.
ALTER TABLE worker_runs ADD COLUMN IF NOT EXISTS dispatch_paused_at timestamptz;
