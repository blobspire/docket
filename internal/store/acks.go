package store

// Laptops (push machines) acknowledge, in their next sync, the deliveries
// and starts a sync handed them. One handed out but never acknowledged (the
// reply was lost on its way, or the laptop stopped before keeping it) is
// handed out again, at most maxHands times.

// maxHands is how many times a delivery or a start is handed to a laptop
// that never acknowledges it.
const maxHands = 5

// NeverAcked is the error of a delivery or start a laptop never
// acknowledged, after maxHands tries.
const NeverAcked = "the laptop never confirmed it got it"

// rehandWithin is how long after it was handed out a delivery or start may
// be handed out again: less than the week a laptop remembers what it got
// (its mailbox's claimed copies, the starts it ran), so it still knows one
// it already has.
const rehandWithin = 6 * 24 * 3600

// Acked records the laptop's acknowledgements: these deliveries and starts
// reached it.
func (s *Store) Acked(machine string, deliveries, starts []string) error {
	tx, err := s.DB.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for _, id := range deliveries {
		if _, err := tx.Exec(`UPDATE deliveries SET ack_due=0 WHERE id=? AND machine=?`, id, machine); err != nil {
			return err
		}
	}
	for _, id := range starts {
		if _, err := tx.Exec(`UPDATE starts SET ack_due=0 WHERE id=? AND machine=?`, id, machine); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// Rehand puts back in line what a laptop was handed before since and never
// acknowledged: deliveries still unconfirmed with no receipt for them among
// the machine's records not yet ingested, and starts with no result among
// them. Called once a sync has sent everything the laptop had, so its
// acknowledgements and records are all in. It returns how many deliveries
// and starts it put back.
func (s *Store) Rehand(machine string, since int64) (deliveries, starts int, err error) {
	tx, err := s.DB.Begin()
	if err != nil {
		return 0, 0, err
	}
	defer tx.Rollback()
	// Handed out too long ago: the laptop may have forgotten it has it.
	old := now() - rehandWithin
	if _, err := tx.Exec(`UPDATE deliveries SET ack_due=0 WHERE machine=? AND ack_due=1 AND sent_at<?`, machine, old); err != nil {
		return 0, 0, err
	}
	if _, err := tx.Exec(`UPDATE starts SET ack_due=0 WHERE machine=? AND ack_due=1 AND sent_at<?`, machine, old); err != nil {
		return 0, 0, err
	}
	// An answer to an item closed since waits while it's closed: sending it
	// again would only restart work that's over (as the deliverer's retry),
	// and an undo of the close lets it go out again.
	noReceipt := `NOT EXISTS (SELECT 1 FROM events e WHERE e.processed=0 AND e.machine=deliveries.machine
		AND e.event='docket.receipt' AND json_extract(e.body,'$.payload.nonce')=deliveries.nonce)
		AND NOT (` + isAnswer + ` AND EXISTS (SELECT 1 FROM items i WHERE i.id=deliveries.item_id AND i.status IN ('done','dismissed','expired')))`
	if _, err := tx.Exec(`UPDATE deliveries SET status='dropped', error=?, ack_due=0
		WHERE machine=? AND status='sent' AND ack_due=1 AND sent_at<? AND attempts>=? AND `+noReceipt, NeverAcked, machine, since, maxHands); err != nil {
		return 0, 0, err
	}
	res, err := tx.Exec(`UPDATE deliveries SET status='pending', ack_due=0
		WHERE machine=? AND status='sent' AND ack_due=1 AND sent_at<? AND `+noReceipt, machine, since)
	if err != nil {
		return 0, 0, err
	}
	n, _ := res.RowsAffected()
	const noResult = `NOT EXISTS (SELECT 1 FROM events e WHERE e.processed=0 AND e.machine=starts.machine
		AND e.event IN ('session.started','session.trusted') AND json_extract(e.body,'$.payload.start_id')=starts.id)`
	if _, err := tx.Exec(`UPDATE starts SET status='expired', error=?, ack_due=0
		WHERE machine=? AND status='sent' AND ack_due=1 AND sent_at<? AND hands>=? AND `+noResult, NeverAcked, machine, since, maxHands); err != nil {
		return 0, 0, err
	}
	res, err = tx.Exec(`UPDATE starts SET status='pending', ack_due=0
		WHERE machine=? AND status='sent' AND ack_due=1 AND sent_at<? AND `+noResult, machine, since)
	if err != nil {
		return 0, 0, err
	}
	m, _ := res.RowsAffected()
	return int(n), int(m), tx.Commit()
}
