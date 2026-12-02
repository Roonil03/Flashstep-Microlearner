-- Apply explicitly before deploying the matching backend. The lock prevents
-- old and new writers from racing the one-time history reconciliation.
BEGIN;
SET LOCAL TIME ZONE 'UTC';
LOCK TABLE review_logs IN SHARE ROW EXCLUSIVE MODE;

CREATE TABLE IF NOT EXISTS review_card_totals (
    user_id UUID NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    card_id UUID NOT NULL,
    total_reviews BIGINT NOT NULL,
    correct_reviews BIGINT NOT NULL,
    again_count BIGINT NOT NULL,
    hard_count BIGINT NOT NULL,
    good_count BIGINT NOT NULL,
    easy_count BIGINT NOT NULL,
    last_rating VARCHAR(10),
    last_reviewed_at TIMESTAMPTZ,
    last_created_at TIMESTAMPTZ,
    last_id UUID,
    PRIMARY KEY(user_id, card_id)
);

-- Card IDs intentionally have no cascading FK here: review-log DELETE triggers
-- remove these rows after card purges, independently of FK trigger ordering.
CREATE TABLE IF NOT EXISTS review_card_days (
    user_id UUID NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    card_id UUID NOT NULL,
    day DATE NOT NULL,
    reviews_count BIGINT NOT NULL,
    PRIMARY KEY(user_id, card_id, day)
);

CREATE TABLE IF NOT EXISTS review_day_totals (
    user_id UUID NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    day DATE NOT NULL,
    reviews_count BIGINT NOT NULL,
    correct_count BIGINT NOT NULL,
    again_count BIGINT NOT NULL,
    hard_count BIGINT NOT NULL,
    good_count BIGINT NOT NULL,
    easy_count BIGINT NOT NULL,
    distinct_cards_reviewed BIGINT NOT NULL,
    previous_sum DOUBLE PRECISION NOT NULL,
    previous_count BIGINT NOT NULL,
    new_sum DOUBLE PRECISION NOT NULL,
    new_count BIGINT NOT NULL,
    PRIMARY KEY(user_id, day)
);

-- Used only when removing/replacing the latest log for a card.
CREATE INDEX IF NOT EXISTS idx_review_logs_latest_card
    ON review_logs(user_id, card_id, reviewed_at DESC, created_at DESC, id DESC);

TRUNCATE review_card_totals, review_card_days, review_day_totals;
INSERT INTO review_card_totals
SELECT user_id, card_id, count(*), count(*) FILTER(WHERE rating<>'again'),
       count(*) FILTER(WHERE rating='again'), count(*) FILTER(WHERE rating='hard'),
       count(*) FILTER(WHERE rating='good'), count(*) FILTER(WHERE rating='easy'),
       NULL, NULL, NULL, NULL
FROM review_logs GROUP BY user_id, card_id;
UPDATE review_card_totals totals SET
    last_rating=latest.rating, last_reviewed_at=latest.reviewed_at,
    last_created_at=latest.created_at, last_id=latest.id
FROM (SELECT DISTINCT ON(user_id,card_id) user_id,card_id,rating,reviewed_at,created_at,id
      FROM review_logs ORDER BY user_id,card_id,reviewed_at DESC,created_at DESC,id DESC) latest
WHERE totals.user_id=latest.user_id AND totals.card_id=latest.card_id;
INSERT INTO review_card_days
SELECT user_id,card_id,(reviewed_at AT TIME ZONE 'UTC')::date,count(*)
FROM review_logs GROUP BY user_id,card_id,(reviewed_at AT TIME ZONE 'UTC')::date;
INSERT INTO review_day_totals
SELECT user_id,(reviewed_at AT TIME ZONE 'UTC')::date,count(*),
       count(*) FILTER(WHERE rating<>'again'), count(*) FILTER(WHERE rating='again'),
       count(*) FILTER(WHERE rating='hard'), count(*) FILTER(WHERE rating='good'),
       count(*) FILTER(WHERE rating='easy'),count(DISTINCT card_id),
       coalesce(sum(previous_interval),0),count(previous_interval),
       coalesce(sum(new_interval),0),count(new_interval)
FROM review_logs GROUP BY user_id,(reviewed_at AT TIME ZONE 'UTC')::date;

CREATE OR REPLACE FUNCTION apply_review_summary_delta(entry review_logs, delta INTEGER)
RETURNS VOID LANGUAGE plpgsql AS $$
DECLARE
    study_day DATE := (entry.reviewed_at AT TIME ZONE 'UTC')::date;
    card_day_count BIGINT;
    distinct_delta INTEGER := 0;
BEGIN
    -- Match application writers; also serialize older/direct history writers.
    PERFORM pg_advisory_xact_lock(hashtextextended(entry.user_id::text,0));
    IF delta=1 THEN
        INSERT INTO review_card_days VALUES(entry.user_id,entry.card_id,study_day,1)
        ON CONFLICT(user_id,card_id,day) DO UPDATE
        SET reviews_count=review_card_days.reviews_count+1
        RETURNING reviews_count INTO card_day_count;
        IF card_day_count=1 THEN distinct_delta := 1; END IF;

        INSERT INTO review_card_totals VALUES(
            entry.user_id,entry.card_id,1,(entry.rating<>'again')::int,
            (entry.rating='again')::int,(entry.rating='hard')::int,
            (entry.rating='good')::int,(entry.rating='easy')::int,
            entry.rating,entry.reviewed_at,entry.created_at,entry.id)
        ON CONFLICT(user_id,card_id) DO UPDATE SET
            total_reviews=review_card_totals.total_reviews+1,
            correct_reviews=review_card_totals.correct_reviews+EXCLUDED.correct_reviews,
            again_count=review_card_totals.again_count+EXCLUDED.again_count,
            hard_count=review_card_totals.hard_count+EXCLUDED.hard_count,
            good_count=review_card_totals.good_count+EXCLUDED.good_count,
            easy_count=review_card_totals.easy_count+EXCLUDED.easy_count;
        UPDATE review_card_totals SET last_rating=entry.rating,
            last_reviewed_at=entry.reviewed_at,last_created_at=entry.created_at,last_id=entry.id
        WHERE user_id=entry.user_id AND card_id=entry.card_id
          AND (last_reviewed_at,last_created_at,last_id)<(entry.reviewed_at,entry.created_at,entry.id);

        INSERT INTO review_day_totals VALUES(
            entry.user_id,study_day,1,(entry.rating<>'again')::int,
            (entry.rating='again')::int,(entry.rating='hard')::int,
            (entry.rating='good')::int,(entry.rating='easy')::int,distinct_delta,
            coalesce(entry.previous_interval,0),(entry.previous_interval IS NOT NULL)::int,
            coalesce(entry.new_interval,0),(entry.new_interval IS NOT NULL)::int)
        ON CONFLICT(user_id,day) DO UPDATE SET
            reviews_count=review_day_totals.reviews_count+1,
            correct_count=review_day_totals.correct_count+EXCLUDED.correct_count,
            again_count=review_day_totals.again_count+EXCLUDED.again_count,
            hard_count=review_day_totals.hard_count+EXCLUDED.hard_count,
            good_count=review_day_totals.good_count+EXCLUDED.good_count,
            easy_count=review_day_totals.easy_count+EXCLUDED.easy_count,
            distinct_cards_reviewed=review_day_totals.distinct_cards_reviewed+EXCLUDED.distinct_cards_reviewed,
            previous_sum=review_day_totals.previous_sum+EXCLUDED.previous_sum,
            previous_count=review_day_totals.previous_count+EXCLUDED.previous_count,
            new_sum=review_day_totals.new_sum+EXCLUDED.new_sum,
            new_count=review_day_totals.new_count+EXCLUDED.new_count;
    ELSE
        UPDATE review_card_days SET reviews_count=reviews_count-1
        WHERE user_id=entry.user_id AND card_id=entry.card_id AND day=study_day
        RETURNING reviews_count INTO card_day_count;
        IF card_day_count=0 THEN
            DELETE FROM review_card_days WHERE user_id=entry.user_id AND card_id=entry.card_id AND day=study_day;
            distinct_delta := 1;
        END IF;
        UPDATE review_day_totals SET reviews_count=reviews_count-1,
            correct_count=correct_count-(entry.rating<>'again')::int,
            again_count=again_count-(entry.rating='again')::int,
            hard_count=hard_count-(entry.rating='hard')::int,
            good_count=good_count-(entry.rating='good')::int,
            easy_count=easy_count-(entry.rating='easy')::int,
            distinct_cards_reviewed=distinct_cards_reviewed-distinct_delta,
            previous_sum=previous_sum-coalesce(entry.previous_interval,0),
            previous_count=previous_count-(entry.previous_interval IS NOT NULL)::int,
            new_sum=new_sum-coalesce(entry.new_interval,0),
            new_count=new_count-(entry.new_interval IS NOT NULL)::int
        WHERE user_id=entry.user_id AND day=study_day;
        DELETE FROM review_day_totals WHERE user_id=entry.user_id AND day=study_day AND reviews_count=0;
        UPDATE review_card_totals SET total_reviews=total_reviews-1,
            correct_reviews=correct_reviews-(entry.rating<>'again')::int,
            again_count=again_count-(entry.rating='again')::int,
            hard_count=hard_count-(entry.rating='hard')::int,
            good_count=good_count-(entry.rating='good')::int,
            easy_count=easy_count-(entry.rating='easy')::int
        WHERE user_id=entry.user_id AND card_id=entry.card_id;
        DELETE FROM review_card_totals WHERE user_id=entry.user_id AND card_id=entry.card_id AND total_reviews=0;
        -- Avoid even an indexed history lookup for unrelated deletions. During
        -- a bulk purge all deleted rows are already invisible to this query.
        IF EXISTS(SELECT 1 FROM review_card_totals
                  WHERE user_id=entry.user_id AND card_id=entry.card_id AND last_id=entry.id) THEN
            UPDATE review_card_totals totals SET last_rating=latest.rating,
                last_reviewed_at=latest.reviewed_at,last_created_at=latest.created_at,last_id=latest.id
            FROM (SELECT rating,reviewed_at,created_at,id FROM review_logs
                  WHERE user_id=entry.user_id AND card_id=entry.card_id
                  ORDER BY reviewed_at DESC,created_at DESC,id DESC LIMIT 1) latest
            WHERE totals.user_id=entry.user_id AND totals.card_id=entry.card_id;
        END IF;
    END IF;
END;
$$;

CREATE OR REPLACE FUNCTION maintain_review_summaries() RETURNS TRIGGER
LANGUAGE plpgsql AS $$
BEGIN
    IF TG_OP IN ('DELETE','UPDATE') THEN PERFORM apply_review_summary_delta(OLD,-1); END IF;
    IF TG_OP IN ('INSERT','UPDATE') THEN PERFORM apply_review_summary_delta(NEW,1); END IF;
    RETURN NULL;
END;
$$;
DROP TRIGGER IF EXISTS trg_review_summaries ON review_logs;
CREATE TRIGGER trg_review_summaries AFTER INSERT OR UPDATE OR DELETE ON review_logs
FOR EACH ROW EXECUTE FUNCTION maintain_review_summaries();

-- Reconcile legacy progress once, including history that predates the current
-- uploader. Later requests read these totals instead of scanning raw logs.
DELETE FROM user_card_progress p WHERE NOT EXISTS(
    SELECT 1 FROM review_card_totals t WHERE t.user_id=p.user_id AND t.card_id=p.card_id);
INSERT INTO user_card_progress(id,user_id,card_id,deck_id,total_reviews,correct_reviews,
    again_count,hard_count,good_count,easy_count,last_rating,current_interval,ease_factor,
    repetition_count,due_timestamp,last_reviewed_at,created_at,updated_at,version)
SELECT md5(t.user_id::text||':'||t.card_id::text)::uuid,t.user_id,t.card_id,c.deck_id,
    t.total_reviews,t.correct_reviews,t.again_count,t.hard_count,t.good_count,t.easy_count,
    t.last_rating,c.interval,c.ease_factor,c.repetition_count,c.due_timestamp,c.last_reviewed_at,NOW(),NOW(),1
FROM review_card_totals t JOIN cards c ON c.id=t.card_id
JOIN decks d ON d.id=c.deck_id AND d.user_id=t.user_id
ON CONFLICT(user_id,card_id) DO UPDATE SET deck_id=EXCLUDED.deck_id,
    total_reviews=EXCLUDED.total_reviews,correct_reviews=EXCLUDED.correct_reviews,
    again_count=EXCLUDED.again_count,hard_count=EXCLUDED.hard_count,
    good_count=EXCLUDED.good_count,easy_count=EXCLUDED.easy_count,last_rating=EXCLUDED.last_rating,
    current_interval=EXCLUDED.current_interval,ease_factor=EXCLUDED.ease_factor,
    repetition_count=EXCLUDED.repetition_count,due_timestamp=EXCLUDED.due_timestamp,
    last_reviewed_at=EXCLUDED.last_reviewed_at,updated_at=NOW(),version=user_card_progress.version+1;

DELETE FROM user_progress p WHERE NOT EXISTS(
    SELECT 1 FROM review_card_totals t JOIN cards c ON c.id=t.card_id
    JOIN decks d ON d.id=c.deck_id AND d.user_id=t.user_id
    WHERE t.user_id=p.user_id AND c.deck_id=p.deck_id);
WITH days AS (
    SELECT DISTINCT r.user_id,c.deck_id,r.day FROM review_card_days r
    JOIN cards c ON c.id=r.card_id JOIN decks d ON d.id=c.deck_id AND d.user_id=r.user_id
), numbered AS (
    SELECT *,day-(row_number() OVER(PARTITION BY user_id,deck_id ORDER BY day))::int AS island FROM days
), runs AS (
    SELECT user_id,deck_id,min(day) AS first_day,max(day) AS last_day,count(*) AS length
    FROM numbered GROUP BY user_id,deck_id,island
), streaks AS (
    SELECT user_id,deck_id,max(length) AS longest,
           coalesce(max(CURRENT_DATE-first_day+1) FILTER(WHERE CURRENT_DATE BETWEEN first_day AND last_day),0) AS current
    FROM runs GROUP BY user_id,deck_id
), totals AS (
    SELECT t.user_id,c.deck_id,sum(t.total_reviews) AS total,sum(t.correct_reviews) AS correct,
           max((t.last_reviewed_at AT TIME ZONE 'UTC')::date) AS last_day
    FROM review_card_totals t JOIN cards c ON c.id=t.card_id
    JOIN decks d ON d.id=c.deck_id AND d.user_id=t.user_id GROUP BY t.user_id,c.deck_id
)
INSERT INTO user_progress(id,user_id,deck_id,total_reviews,correct_reviews,current_streak,longest_streak,last_review_date,updated_at,version)
SELECT md5(t.user_id::text||':'||t.deck_id::text)::uuid,t.user_id,t.deck_id,t.total,t.correct,
       s.current,s.longest,t.last_day,NOW(),1
FROM totals t JOIN streaks s USING(user_id,deck_id)
ON CONFLICT(user_id,deck_id) DO UPDATE SET total_reviews=EXCLUDED.total_reviews,
    correct_reviews=EXCLUDED.correct_reviews,current_streak=EXCLUDED.current_streak,
    longest_streak=EXCLUDED.longest_streak,last_review_date=EXCLUDED.last_review_date,
    updated_at=NOW(),version=user_progress.version+1;

DELETE FROM analytics_daily_stats;
INSERT INTO analytics_daily_stats(user_id,day,reviews_count,correct_count,again_count,hard_count,good_count,easy_count,
    distinct_cards_reviewed,average_previous_interval,average_new_interval,created_at,updated_at)
SELECT user_id,day,reviews_count,correct_count,again_count,hard_count,good_count,easy_count,
    distinct_cards_reviewed,coalesce(previous_sum/nullif(previous_count,0),0),coalesce(new_sum/nullif(new_count,0),0),NOW(),NOW()
FROM review_day_totals;

COMMIT;
