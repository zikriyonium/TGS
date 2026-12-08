-- 0004_jobs_and_dead_letters (down)

BEGIN;

DROP TABLE IF EXISTS job_state;
DROP TABLE IF EXISTS dead_letters;

COMMIT;
