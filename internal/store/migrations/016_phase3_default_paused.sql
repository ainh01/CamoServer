INSERT INTO phase3.queue_state(id, paused) VALUES (true, true)
ON CONFLICT (id) DO UPDATE SET paused=true, updated_at=now();
