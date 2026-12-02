package v1

import (
	"backend/internal/repositories"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/lib/pq"
)

type syncReconciliation struct {
	Version             int
	MissingDeckIDs      []string
	MissingCardIDs      []string
	MissingReviewLogIDs []string
}

type syncInputError struct{ message string }

func (e *syncInputError) Error() string { return e.message }
func invalidSync(message string) error  { return &syncInputError{message} }

type deckRevision struct {
	version          int
	owner            uuid.UUID
	updated          time.Time
	deleted          bool
	descriptionBytes int
}
type cardRevision struct {
	version               int
	deck, owner           uuid.UUID
	updated               time.Time
	deleted, reviewed     bool
	frontBytes, backBytes int
}
type logReference struct{ user, card uuid.UUID }

// writeSyncRows bounds bind parameters and round trips, including legacy uploads.
func writeSyncRows(ctx context.Context, tx *sql.Tx, prefix, suffix string, rows [][]any) error {
	const batchSize = 200
	for offset := 0; offset < len(rows); offset += batchSize {
		end := min(offset+batchSize, len(rows))
		args := []any{}
		values := []string{}
		for _, row := range rows[offset:end] {
			slots := make([]string, len(row))
			for i, value := range row {
				args = append(args, value)
				slots[i] = fmt.Sprintf("$%d", len(args))
			}
			values = append(values, "("+strings.Join(slots, ",")+")")
		}
		if _, err := tx.ExecContext(ctx, prefix+strings.Join(values, ",")+suffix, args...); err != nil {
			return err
		}
	}
	return nil
}

func applySyncChanges(ctx context.Context, tx *sql.Tx, user uuid.UUID, decks []syncDeck, cards []syncCard, logs []syncReviewLog, result *syncReconciliation) error {
	if err := lockSyncUpload(ctx, tx, user); err != nil {
		return err
	}
	before, err := readContentUsage(ctx, tx, user)
	if err != nil {
		return err
	}
	claims := []string{}
	for _, d := range decks {
		claims = append(claims, "deck:"+d.ID.String())
	}
	for _, c := range cards {
		claims = append(claims, "card:"+c.ID.String(), "deck:"+c.DeckID.String())
	}
	for _, l := range logs {
		claims = append(claims, "card:"+l.CardID.String(), "review_log:"+l.ID.String())
	}
	if err := repositories.TryLockContentIDs(ctx, tx, claims); err != nil {
		return err
	}
	deckIDs, cardIDs, logIDs := []string{}, []string{}, []string{}
	deletedDeckIDs := []string{}
	for _, d := range decks {
		deckIDs = append(deckIDs, d.ID.String())
		if d.IsDeleted {
			deletedDeckIDs = append(deletedDeckIDs, d.ID.String())
		}
	}
	for _, c := range cards {
		deckIDs = append(deckIDs, c.DeckID.String())
		cardIDs = append(cardIDs, c.ID.String())
	}
	for _, l := range logs {
		cardIDs = append(cardIDs, l.CardID.String())
		logIDs = append(logIDs, l.ID.String())
	}
	// A consistent order is shared with direct card creation's parent-row lock.
	locked, err := tx.QueryContext(ctx, `SELECT id FROM decks WHERE user_id=$1 AND
 (id=ANY($2::uuid[]) OR id IN(SELECT deck_id FROM cards WHERE id=ANY($3::uuid[]))) ORDER BY id FOR UPDATE`, user, pq.Array(deckIDs), pq.Array(cardIDs))
	if err != nil {
		return err
	}
	for locked.Next() {
		var id uuid.UUID
		if err = locked.Scan(&id); err != nil {
			locked.Close()
			return err
		}
	}
	err = locked.Err()
	locked.Close()
	if err != nil {
		return err
	}
	deckState := map[uuid.UUID]deckRevision{}
	rows, err := tx.QueryContext(ctx, `SELECT id,user_id,updated_at,is_deleted,version,octet_length(COALESCE(description,'')) FROM decks WHERE id=ANY($1::uuid[]) OR id IN(SELECT deck_id FROM cards WHERE id=ANY($2::uuid[]))`, pq.Array(deckIDs), pq.Array(cardIDs))
	if err != nil {
		return err
	}
	for rows.Next() {
		var id uuid.UUID
		var d deckRevision
		if err = rows.Scan(&id, &d.owner, &d.updated, &d.deleted, &d.version, &d.descriptionBytes); err != nil {
			rows.Close()
			return err
		}
		deckState[id] = d
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return err
	}
	ownedIDs := []string{}
	for id, d := range deckState {
		if d.owner == user {
			ownedIDs = append(ownedIDs, id.String())
		}
	}
	cardState := map[uuid.UUID]cardRevision{}
	counts := map[uuid.UUID]int{}
	rows, err = tx.QueryContext(ctx, `SELECT c.id,c.deck_id,d.user_id,c.updated_at,c.is_deleted,c.version,octet_length(c.front),octet_length(c.back),
 EXISTS(SELECT 1 FROM review_logs rl WHERE rl.card_id=c.id AND rl.user_id=$1)
	 FROM cards c JOIN decks d ON d.id=c.deck_id WHERE c.deck_id=ANY($2::uuid[]) OR c.id=ANY($3::uuid[])`, user, pq.Array(deletedDeckIDs), pq.Array(cardIDs))
	if err != nil {
		return err
	}
	for rows.Next() {
		var id uuid.UUID
		var c cardRevision
		if err = rows.Scan(&id, &c.deck, &c.owner, &c.updated, &c.deleted, &c.version, &c.frontBytes, &c.backBytes, &c.reviewed); err != nil {
			rows.Close()
			return err
		}
		cardState[id] = c
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return err
	}
	// Counts cover whole decks without materializing unrelated card revisions.
	rows, err = tx.QueryContext(ctx, `SELECT deck_id,count(*) FROM cards WHERE deck_id=ANY($1::uuid[]) AND NOT is_deleted GROUP BY deck_id`, pq.Array(ownedIDs))
	if err != nil {
		return err
	}
	for rows.Next() {
		var id uuid.UUID
		var count int
		if err = rows.Scan(&id, &count); err != nil {
			rows.Close()
			return err
		}
		counts[id] = count
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return err
	}
	existingLogs := map[uuid.UUID]logReference{}
	rows, err = tx.QueryContext(ctx, `SELECT id,user_id,card_id FROM review_logs WHERE id=ANY($1::uuid[])`, pq.Array(logIDs))
	if err != nil {
		return err
	}
	for rows.Next() {
		var id uuid.UUID
		var l logReference
		if err = rows.Scan(&id, &l.user, &l.card); err != nil {
			rows.Close()
			return err
		}
		existingLogs[id] = l
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return err
	}

	acceptedDecks := map[uuid.UUID]syncDeck{}
	acceptedCards := []syncCard{}
	cascades := map[uuid.UUID]time.Time{}
	impactedCards := map[uuid.UUID]bool{}
	for _, d := range decks {
		old, exists := deckState[d.ID]
		if exists && old.owner != user {
			return invalidSync("deck id belongs to another account")
		}
		if !exists && result.Version == 1 && !d.AllowCreate {
			result.MissingDeckIDs = append(result.MissingDeckIDs, d.ID.String())
			continue
		}
		if exists && result.Version == 1 && old.deleted && !d.IsDeleted && d.AllowCreate {
			// A create whose acknowledgment was lost can collide with a later
			// remote deletion. Keep the tombstone and report the local content.
			result.MissingDeckIDs = append(result.MissingDeckIDs, d.ID.String())
			continue
		}
		if exists && result.Version == 1 && d.IsDeleted != old.deleted && d.Version <= old.version {
			continue
		}
		if exists && old.deleted && d.IsDeleted {
			continue
		}
		// Receipt-time defaults cannot order a retry against an existing row.
		// Without an operation timestamp, only a newer revision proves an edit.
		if exists && !d.HasUpdatedAt && d.Version <= old.version {
			continue
		}
		if exists && d.HasUpdatedAt && !d.UpdatedAt.After(old.updated) && !(d.IsDeleted != old.deleted && d.Version > old.version) {
			continue
		}
		descriptionBytes := 0
		if d.Description != nil {
			descriptionBytes = len(*d.Description)
		}
		if !d.IsDeleted && !fieldBytesAllow(old.descriptionBytes, descriptionBytes, maxDescriptionBytes) {
			return invalidSync("content text exceeds the field limit")
		}
		if d.IsDeleted {
			descriptionBytes = 0
			// Tombstones retain identity and revisions, not unbounded incoming text.
			d.Description = nil
			d.UpdatedAt = time.Now().UTC()
		}
		if d.Version == 0 {
			// Missing versions cannot establish ordering, but persisted records
			// must carry a valid revision that can be uploaded again.
			d.Version = max(1, old.version)
		}
		deckState[d.ID] = deckRevision{version: d.Version, owner: user, updated: d.UpdatedAt, deleted: d.IsDeleted, descriptionBytes: descriptionBytes}
		acceptedDecks[d.ID] = d
		if d.IsDeleted {
			// Only the first accepted cascade sees active child rows. A later deck undo
			// does not implicitly resurrect cards; explicit card operations do that.
			if _, ok := cascades[d.ID]; !ok {
				cascades[d.ID] = d.UpdatedAt
			}
			for id, c := range cardState {
				if c.deck == d.ID && !c.deleted {
					c.deleted = true
					if d.UpdatedAt.After(c.updated) {
						c.updated = d.UpdatedAt
					}
					cardState[id] = c
					counts[d.ID]--
					if c.reviewed {
						impactedCards[id] = true
					}
				}
			}
		}
	}
	deckRows := [][]any{}
	for _, id := range sortedSyncIDs(acceptedDecks) {
		d := acceptedDecks[id]
		deckRows = append(deckRows, []any{d.ID, user, d.Title, nullableStringValue(d.Description), d.IsPublic, d.CreatedAt, d.UpdatedAt, d.Version, d.IsDeleted})
	}
	if err := writeSyncRows(ctx, tx, `INSERT INTO decks(id,user_id,title,description,is_public,created_at,updated_at,version,is_deleted) VALUES `,
		` ON CONFLICT(id) DO UPDATE SET title=EXCLUDED.title,description=EXCLUDED.description,is_public=EXCLUDED.is_public,updated_at=EXCLUDED.updated_at,version=EXCLUDED.version,is_deleted=EXCLUDED.is_deleted WHERE decks.user_id=EXCLUDED.user_id`, deckRows); err != nil {
		return err
	}
	// Detect concurrent cross-account UUID collisions without acknowledging them.
	if len(deckRows) > 0 {
		var bad bool
		if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM decks WHERE id=ANY($1::uuid[]) AND user_id<>$2)`, pq.Array(deckIDs), user).Scan(&bad); err != nil {
			return err
		}
		if bad {
			return invalidSync("deck id belongs to another account")
		}
	}
	cascadeRows := [][]any{}
	for _, id := range sortedSyncIDs(cascades) {
		cascadeRows = append(cascadeRows, []any{id.String(), cascades[id]})
	}
	if err := writeSyncRows(ctx, tx, `UPDATE cards c SET is_deleted=true,updated_at=GREATEST(c.updated_at,v.at),version=c.version+CASE WHEN c.updated_at<v.at THEN 1 ELSE 0 END FROM (VALUES `,
		`) AS input(id,stamp) CROSS JOIN LATERAL(SELECT input.id::uuid AS id,input.stamp::timestamptz AS at) v WHERE c.deck_id=v.id AND NOT c.is_deleted`, cascadeRows); err != nil {
		return err
	}
	// Existing UPDATE triggers stamp server time. Read actual revisions after
	// deck writes/cascades instead of assuming payload timestamps survived.
	revisionIDs := []string{}
	for id := range deckState {
		revisionIDs = append(revisionIDs, id.String())
	}
	rows, err = tx.QueryContext(ctx, `SELECT id,user_id,updated_at,is_deleted,version,octet_length(COALESCE(description,'')) FROM decks WHERE id=ANY($1::uuid[])`, pq.Array(revisionIDs))
	if err != nil {
		return err
	}
	for rows.Next() {
		var id uuid.UUID
		var d deckRevision
		if err = rows.Scan(&id, &d.owner, &d.updated, &d.deleted, &d.version, &d.descriptionBytes); err != nil {
			rows.Close()
			return err
		}
		deckState[id] = d
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return err
	}
	if len(cascades) > 0 {
		ids := []string{}
		for id := range cascades {
			ids = append(ids, id.String())
		}
		rows, err = tx.QueryContext(ctx, `SELECT id,updated_at,is_deleted,version FROM cards WHERE deck_id=ANY($1::uuid[])`, pq.Array(ids))
		if err != nil {
			return err
		}
		for rows.Next() {
			var id uuid.UUID
			var stamp time.Time
			var deleted bool
			var version int
			if err = rows.Scan(&id, &stamp, &deleted, &version); err != nil {
				rows.Close()
				return err
			}
			c := cardState[id]
			c.updated = stamp
			c.deleted = deleted
			c.version = version
			cardState[id] = c
		}
		err = rows.Err()
		rows.Close()
		if err != nil {
			return err
		}
	}

	for _, c := range cards {
		old, exists := cardState[c.ID]
		if exists && old.owner != user {
			return invalidSync("card id belongs to another account")
		}
		deck, ok := deckState[c.DeckID]
		if !ok && result.Version == 1 {
			result.MissingDeckIDs = append(result.MissingDeckIDs, c.DeckID.String())
			result.MissingCardIDs = append(result.MissingCardIDs, c.ID.String())
			continue
		}
		if !ok || deck.owner != user {
			return invalidSync("card references a missing or unauthorized deck")
		}
		if !exists && result.Version == 1 && !c.AllowCreate {
			result.MissingCardIDs = append(result.MissingCardIDs, c.ID.String())
			continue
		}
		if exists && result.Version == 1 && old.deleted && !c.IsDeleted && c.AllowCreate {
			result.MissingCardIDs = append(result.MissingCardIDs, c.ID.String())
			if deck.deleted {
				result.MissingDeckIDs = append(result.MissingDeckIDs, c.DeckID.String())
			}
			continue
		}
		if exists && result.Version == 1 && c.IsDeleted != old.deleted && c.Version <= old.version {
			continue
		}
		if exists && old.deleted && c.IsDeleted {
			continue
		}
		if c.IsDeleted && c.FromDeckDeletion && !deck.deleted {
			// A rejected or subsequently undone parent deletion must not leave
			// its separately batched child tombstones applied to an active deck.
			continue
		}
		if exists && !c.HasUpdatedAt && c.Version <= old.version {
			continue
		}
		if deck.deleted && !c.IsDeleted {
			if !exists && result.Version == 1 {
				// A new offline card still needs its parent even while the parent
				// tombstone is retained. Do not acknowledge an unpersisted create.
				result.MissingDeckIDs = append(result.MissingDeckIDs, c.DeckID.String())
				result.MissingCardIDs = append(result.MissingCardIDs, c.ID.String())
				continue
			}
			if !c.UpdatedAt.After(deck.updated) {
				continue
			}
			return invalidSync("cannot apply active card changes to a deleted deck")
		}
		if exists && c.HasUpdatedAt && !c.UpdatedAt.After(old.updated) && !(c.IsDeleted != old.deleted && c.Version > old.version) {
			continue
		}
		if !c.IsDeleted && (!fieldBytesAllow(old.frontBytes, len(c.Front), maxCardTextBytes) ||
			!fieldBytesAllow(old.backBytes, len(c.Back), maxCardTextBytes)) {
			return invalidSync("content text exceeds the field limit")
		}
		if exists && !old.deleted {
			counts[old.deck]--
		}
		if !c.IsDeleted {
			counts[c.DeckID]++
			if counts[c.DeckID] > maxCardsPerDeck {
				return invalidSync("a deck can contain at most 50 cards")
			}
		}
		if c.IsDeleted {
			c.Front, c.Back = "", ""
			c.UpdatedAt = time.Now().UTC()
		}
		if c.Version == 0 {
			c.Version = max(1, old.version)
		}
		acceptedCards = append(acceptedCards, c)
		cardState[c.ID] = cardRevision{version: c.Version, deck: c.DeckID, owner: user, updated: c.UpdatedAt, deleted: c.IsDeleted, reviewed: old.reviewed, frontBytes: len(c.Front), backBytes: len(c.Back)}
		if old.reviewed {
			impactedCards[c.ID] = true
		}
	}
	acceptedLogs := map[uuid.UUID]syncReviewLog{}
	for _, l := range logs {
		if l.UserID != user {
			return invalidSync("review log user_id does not match authenticated user")
		}
		card, ok := cardState[l.CardID]
		if !ok && result.Version == 1 {
			result.MissingReviewLogIDs = append(result.MissingReviewLogIDs, l.ID.String())
			continue
		}
		if !ok || card.owner != user {
			return invalidSync("review log references a missing or unauthorized card")
		}
		if old, ok := existingLogs[l.ID]; ok {
			if old.user != user || old.card != l.CardID {
				return invalidSync("review log id collision")
			}
			continue
		}
		acceptedLogs[l.ID] = l
		existingLogs[l.ID] = logReference{user, l.CardID}
		impactedCards[l.CardID] = true
	}
	// Keep every accepted mutation in validation order. Tombstone timestamps
	// use server receipt time, and repeated IDs may have intermediate moves
	// that free capacity required by later writes under main's card limit trigger.
	for offset := 0; offset < len(acceptedCards); {
		cardRows := [][]any{}
		batchIDs := map[uuid.UUID]bool{}
		end := offset
		for end < len(acceptedCards) && len(cardRows) < 200 {
			c := acceptedCards[end]
			if batchIDs[c.ID] {
				// PostgreSQL cannot update one ID twice in a single UPSERT.
				break
			}
			batchIDs[c.ID] = true
			cardRows = append(cardRows, []any{c.ID, c.DeckID, c.Front, c.Back, c.State, c.Interval, c.EaseFactor, c.RepetitionCount, nullableTimeValue(c.DueTimestamp), nullableTimeValue(c.LastReviewedAt), c.CreatedAt, c.UpdatedAt, c.Version, c.IsDeleted})
			end++
		}
		if err := writeSyncRows(ctx, tx, `INSERT INTO cards(id,deck_id,front,back,state,interval,ease_factor,repetition_count,due_timestamp,last_reviewed_at,created_at,updated_at,version,is_deleted) VALUES `,
			` ON CONFLICT(id) DO UPDATE SET deck_id=EXCLUDED.deck_id,front=EXCLUDED.front,back=EXCLUDED.back,state=EXCLUDED.state,interval=EXCLUDED.interval,ease_factor=EXCLUDED.ease_factor,repetition_count=EXCLUDED.repetition_count,due_timestamp=EXCLUDED.due_timestamp,last_reviewed_at=EXCLUDED.last_reviewed_at,updated_at=EXCLUDED.updated_at,version=EXCLUDED.version,is_deleted=EXCLUDED.is_deleted WHERE cards.deck_id IN(SELECT id FROM decks WHERE user_id=(SELECT user_id FROM decks WHERE id=EXCLUDED.deck_id))`, cardRows); err != nil {
			return err
		}
		offset = end
	}
	if len(acceptedCards) > 0 {
		var bad bool
		if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM cards c JOIN decks d ON d.id=c.deck_id WHERE c.id=ANY($1::uuid[]) AND d.user_id<>$2)`, pq.Array(cardIDs), user).Scan(&bad); err != nil {
			return err
		}
		if bad {
			return invalidSync("card id belongs to another account")
		}
	}
	logRows := [][]any{}
	for _, id := range sortedSyncIDs(acceptedLogs) {
		l := acceptedLogs[id]
		logRows = append(logRows, []any{l.ID, user, l.CardID, l.Rating, l.PreviousInterval, l.NewInterval, l.ReviewedAt, nullableUUIDValue(l.DeviceID), l.CreatedAt})
	}
	if err := writeSyncRows(ctx, tx, `INSERT INTO review_logs(id,user_id,card_id,rating,previous_interval,new_interval,reviewed_at,device_id,created_at) VALUES `, ` ON CONFLICT(id) DO NOTHING`, logRows); err != nil {
		return err
	}
	if len(logRows) > 0 {
		var bad bool
		if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM review_logs WHERE id=ANY($1::uuid[]) AND user_id<>$2)`, pq.Array(logIDs), user).Scan(&bad); err != nil {
			return err
		}
		if bad {
			return invalidSync("review log id collision")
		}
	}
	if err := checkContentUsage(ctx, tx, user, before); err != nil {
		return err
	}
	progress := repositories.NewProgressRepository()
	for _, id := range sortedSyncIDs(impactedCards) {
		if err := progress.RecomputeUserCardProgress(ctx, tx, user.String(), id.String()); err != nil {
			return err
		}
	}
	// Deck streaks can span a lifetime of distinct days. History/card-move
	// triggers invalidate their cache; analytics refreshes it on demand instead
	// of doing that work while an upload holds the account lock.
	if len(acceptedLogs) > 0 {
		return repositories.NewAnalyticsRepository(nil).RefreshUserAnalyticsTx(ctx, tx, user.String(), time.Now().UTC())
	}
	return nil
}

func sortedSyncIDs[T any](values map[uuid.UUID]T) []uuid.UUID {
	ids := make([]uuid.UUID, 0, len(values))
	for id := range values {
		ids = append(ids, id)
	}
	sort.Slice(ids, func(i, j int) bool { return ids[i].String() < ids[j].String() })
	return ids
}

func syncErrorStatus(err error) int {
	if errors.Is(err, errContentBudget) {
		return 409
	}
	var input *syncInputError
	if errors.As(err, &input) {
		return 400
	}
	return 500
}
