BEGIN;
SET LOCAL TIME ZONE 'UTC';
LOCK TABLE review_logs, cards IN SHARE ROW EXCLUSIVE MODE;

-- A sync fingerprint must not count lifetime history. The same revision also
-- invalidates the dashboard's current-streak cache for old and new writers.
CREATE TABLE IF NOT EXISTS review_user_state (
    user_id UUID PRIMARY KEY REFERENCES users(id) ON DELETE CASCADE,
    revision BIGINT NOT NULL DEFAULT 0,
    computed_revision BIGINT NOT NULL DEFAULT -1,
    computed_day DATE,
    current_streak INT NOT NULL DEFAULT 0
);
CREATE TABLE IF NOT EXISTS review_deck_state (
    deck_id UUID PRIMARY KEY REFERENCES decks(id) ON DELETE CASCADE,
    revision BIGINT NOT NULL DEFAULT 0,
    computed_revision BIGINT NOT NULL DEFAULT -1,
    computed_day DATE
);
INSERT INTO review_user_state(user_id) SELECT id FROM users
ON CONFLICT(user_id) DO UPDATE SET computed_revision=-1;
INSERT INTO review_deck_state(deck_id) SELECT id FROM decks
ON CONFLICT(deck_id) DO UPDATE SET computed_revision=-1;

CREATE OR REPLACE FUNCTION invalidate_review_cache(account UUID, card UUID)
RETURNS VOID LANGUAGE plpgsql AS $$
BEGIN
    -- The summary delta already holds this account's advisory transaction lock.
    -- A parent account/card may already be invisible during cascading purges.
    INSERT INTO review_user_state(user_id,revision)
    SELECT id,1 FROM users WHERE id=account
    ON CONFLICT(user_id) DO UPDATE SET revision=review_user_state.revision+1;
    INSERT INTO review_deck_state(deck_id,revision)
    SELECT c.deck_id,1 FROM cards c JOIN decks d ON d.id=c.deck_id
    WHERE c.id=card AND d.user_id=account
    ON CONFLICT(deck_id) DO UPDATE SET revision=review_deck_state.revision+1;
END;
$$;

CREATE OR REPLACE FUNCTION maintain_review_summaries() RETURNS TRIGGER
LANGUAGE plpgsql AS $$
BEGIN
    IF TG_OP IN ('DELETE','UPDATE') THEN
        PERFORM apply_review_summary_delta(OLD,-1);
        PERFORM invalidate_review_cache(OLD.user_id,OLD.card_id);
    END IF;
    IF TG_OP IN ('INSERT','UPDATE') THEN
        PERFORM apply_review_summary_delta(NEW,1);
        PERFORM invalidate_review_cache(NEW.user_id,NEW.card_id);
    END IF;
    RETURN NULL;
END;
$$;

-- Moving or purging a card changes which deck owns its history. Front/back,
-- scheduling and soft-delete edits do not change historical deck statistics.
CREATE OR REPLACE FUNCTION invalidate_moved_card_progress() RETURNS TRIGGER
LANGUAGE plpgsql AS $$
DECLARE
    account UUID;
BEGIN
    IF TG_OP='UPDATE' AND OLD.deck_id=NEW.deck_id THEN RETURN NEW; END IF;
    SELECT user_id INTO account FROM decks WHERE id=OLD.deck_id;
    IF account IS NOT NULL THEN
        PERFORM pg_advisory_xact_lock(hashtextextended(account::text,0));
        INSERT INTO review_deck_state(deck_id,revision)
        SELECT id,1 FROM decks WHERE id=OLD.deck_id
        ON CONFLICT(deck_id) DO UPDATE SET revision=review_deck_state.revision+1;
    END IF;
    IF TG_OP='UPDATE' THEN
        SELECT user_id INTO account FROM decks WHERE id=NEW.deck_id;
        IF account IS NOT NULL THEN
            PERFORM pg_advisory_xact_lock(hashtextextended(account::text,0));
            INSERT INTO review_deck_state(deck_id,revision)
            SELECT id,1 FROM decks WHERE id=NEW.deck_id
            ON CONFLICT(deck_id) DO UPDATE SET revision=review_deck_state.revision+1;
        END IF;
        RETURN NEW;
    END IF;
    RETURN OLD;
END;
$$;
DROP TRIGGER IF EXISTS trg_cards_review_progress ON cards;
CREATE TRIGGER trg_cards_review_progress BEFORE UPDATE OF deck_id OR DELETE ON cards
FOR EACH ROW EXECUTE FUNCTION invalidate_moved_card_progress();

COMMIT;
