package codex

import (
	"context"
	"errors"
	"fmt"
	"os"
	"time"
)

// Hints are disposable and scoped to an exact lookup. The validation sets have
// the same history-dependent size as walkThreadItems; no transcript is retained.
type sendDiscoveryKey struct {
	clientID, textDigest, action, optionsDigest string
	identities                                  bool
}

type sendDiscoveryLookup struct {
	threadID string
	key      sendDiscoveryKey
}

type sendDiscoverySource struct {
	cwd, path, identity string
	generation          uint64
	file                os.FileInfo
	tail                []byte
}

type sendDiscoveryAnchor struct{ itemID, turnID string }

func discoveryAnchor(entry threadItemEntry) sendDiscoveryAnchor {
	return sendDiscoveryAnchor{stringValue(entry.Item["id"]), entry.TurnID}
}

type sendDiscoveryCatchup struct {
	walk          threadItemWalk
	target, head  sendDiscoveryAnchor
	targetReached bool
}

type sendDiscovery struct {
	key            sendDiscoveryKey
	source         sendDiscoverySource
	walk           threadItemWalk
	match          sentMessageMatch
	identities     map[string]messageIdentityRecord
	head           sendDiscoveryAnchor
	complete       bool
	negativeProven bool
	negativeSize   int64
	catchup        *sendDiscoveryCatchup
	lastUsed       time.Time
}

func (c *Client) takeSendDiscovery(threadID string, key sendDiscoveryKey, negativeOnly bool) *sendDiscovery {
	c.sendDiscoveryMu.Lock()
	defer c.sendDiscoveryMu.Unlock()
	now := time.Now()
	for id, hint := range c.sendDiscoveries {
		if now.Sub(hint.lastUsed) > pageCursorIdle {
			delete(c.sendDiscoveries, id)
		}
	}
	lookup := sendDiscoveryLookup{threadID, key}
	hint := c.sendDiscoveries[lookup]
	if hint != nil && hint.key == key && (!negativeOnly || hint.negativeProven) {
		delete(c.sendDiscoveries, lookup)
		return hint
	}
	return nil
}

func (c *Client) saveSendDiscovery(threadID string, hint *sendDiscovery) {
	c.sendDiscoveryMu.Lock()
	defer c.sendDiscoveryMu.Unlock()
	if c.pageContext.Err() != nil {
		return
	}
	lookup := sendDiscoveryLookup{threadID, hint.key}
	if hint.identities != nil && !hint.key.identities {
		// Indexed lookups keep one exact checkpoint alongside the shared index.
		// A different UUID can start another full walk after an indexed hit.
		for id, entry := range c.sendDiscoveries {
			if id.threadID == threadID && !id.key.identities && entry.identities != nil {
				delete(c.sendDiscoveries, id)
			}
		}
	}
	// Replacing this exact hint must not evict another request at the global cap.
	delete(c.sendDiscoveries, lookup)
	for len(c.sendDiscoveries) >= pageCursorLimit {
		var oldestID sendDiscoveryLookup
		var oldest *sendDiscovery
		for id, entry := range c.sendDiscoveries {
			if oldest == nil || entry.lastUsed.Before(oldest.lastUsed) {
				oldestID, oldest = id, entry
			}
		}
		delete(c.sendDiscoveries, oldestID)
	}
	hint.lastUsed = time.Now()
	c.sendDiscoveries[lookup] = hint
}

func (c *Client) sendDiscoverySource(ctx context.Context, threadID string) (sendDiscoverySource, error) {
	// ReadThreadMetadata's public projection omits createdAt. Keep the raw
	// lineage used by pageIdentity and the native metadata-only request shape.
	var metadata struct {
		Thread map[string]any `json:"thread"`
	}
	if err := c.Request(ctx, "thread/read", map[string]any{"threadId": threadID, "includeTurns": false}, &metadata); err != nil {
		return sendDiscoverySource{}, err
	}
	thread := metadata.Thread
	if thread == nil || stringValue(thread["id"]) != threadID {
		return sendDiscoverySource{}, errors.New("send discovery returned the wrong thread")
	}
	source := sendDiscoverySource{cwd: stringValue(thread["cwd"]), path: stringValue(thread["path"]),
		identity: pageIdentity(thread), generation: c.pageGeneration()}
	if source.cwd == "" || source.path == "" {
		return sendDiscoverySource{}, errors.New("send discovery requires rollout source identity")
	}
	var err error
	source.file, err = pageFile(source.path)
	if err != nil {
		return sendDiscoverySource{}, err
	}
	source.tail, err = pageRolloutTail(source.path, source.file.Size())
	return source, err
}

func (source sendDiscoverySource) valid(current sendDiscoverySource) bool {
	return source.generation == current.generation && source.sameRollout(current)
}

func (source sendDiscoverySource) sameRollout(current sendDiscoverySource) bool {
	return source.cwd == current.cwd && source.path == current.path && source.identity == current.identity &&
		os.SameFile(source.file, current.file) && current.file.Size() >= source.file.Size() &&
		(current.file.Size() != source.file.Size() || current.file.ModTime().Equal(source.file.ModTime())) &&
		pageMetadataTailMatches(source.path, source.file, source.file.Size(), source.tail)
}

// SendAttemptedWithOptionsResumable has the same final result and atomic
// history-receipt import as SendAttemptedWithOptions. Canceled calls retain only
// completed, validated proof pages for the next explicit call on this client.
// Incomplete proof always returns an error. This method never submits input.
func (c *Client) SendAttemptedWithOptionsResumable(
	ctx context.Context, threadID, text, clientID, action string, options TurnOptions,
) (bool, error) {
	return c.sendAttemptedWithOptionsResumable(ctx, threadID, text, clientID, action, options, false)
}

// SendAttemptedWithOptionsIndexed has the same resumable receipt proof as
// SendAttemptedWithOptionsResumable. A complete negative also retains a
// per-thread identity index, so later calls can prove absence by validating
// the same source and refreshing the native head under the queue lock.
// A nonempty client ID is required. Indexed hits still require exact receipt
// proof. This method never sends.
func (c *Client) SendAttemptedWithOptionsIndexed(
	ctx context.Context, threadID, text, clientID, action string, options TurnOptions,
) (bool, error) {
	if clientID == "" {
		return false, errors.New("indexed send discovery requires a client message ID")
	}
	return c.sendAttemptedWithOptionsResumable(ctx, threadID, text, clientID, action, options, true)
}

func (c *Client) sendAttemptedWithOptionsResumable(
	ctx context.Context, threadID, text, clientID, action string, options TurnOptions, indexAbsence bool,
) (found bool, err error) {
	normalized, err := normalizeTurnOptions(options)
	if err != nil {
		return false, err
	}
	lock := c.queueUpdateLock(threadID)
	if err := lock.LockContext(ctx); err != nil {
		return false, err
	}
	defer lock.Unlock()
	key := sendDiscoveryKey{clientID: clientID, textDigest: queueTextDigest(text), action: action, optionsDigest: normalized.Digest}
	found, err = c.sendDiscoveryAttempt(threadID, clientID, text, action, normalized.Digest)
	if err != nil || found {
		return found, err
	}
	hint, _, err := c.discoverSendHistory(ctx, threadID, text, clientID, key, indexAbsence, false)
	if err != nil {
		return false, err
	}
	if !hint.match.found {
		defer c.saveSendDiscovery(threadID, hint)
	}

	if err := ctx.Err(); err != nil {
		return false, err
	}
	// Another client may have crossed admission while network reads ran. An
	// old negative never overrides the authoritative durable attempt.
	found, err = c.sendDiscoveryAttempt(threadID, clientID, text, action, normalized.Digest)
	if err != nil || found {
		return found, err
	}
	if !hint.match.found {
		if indexAbsence && hint.identities != nil {
			// Transfer the complete proof to the shared key. Exact and shared
			// lookups must never hold mutable copies of the same walk.
			hint.key = sendDiscoveryKey{identities: true}
		}
		return false, nil
	}
	if err := c.recordSendAttemptWithReceipt(threadID, clientID, text, action, hint.match.receipt.Steered, options, &hint.match.receipt); err != nil {
		return false, err
	}
	return true, nil
}

// Both receipt discovery and read-only identity indexing use the same validated
// native pages, append catch-up and disposable cancellation checkpoints.
// onePage limits an index warmup to one validated page per call.
func (c *Client) discoverSendHistory(
	ctx context.Context, threadID, text, clientID string, key sendDiscoveryKey, indexAbsence, onePage bool,
) (_ *sendDiscovery, complete bool, err error) {
	hint := c.takeSendDiscovery(threadID, key, false)
	if hint == nil && indexAbsence {
		hint = c.takeIndexedAbsence(threadID, key)
	}
	source, err := c.sendDiscoverySource(ctx, threadID)
	if err != nil {
		if hint != nil {
			c.saveSendDiscovery(threadID, hint)
		}
		return nil, false, err
	}
	borrowed := false
	if hint != nil && !hint.source.valid(source) {
		if onePage && (hint.source.generation == source.generation || !hint.source.sameRollout(source)) {
			return nil, false, errors.New("send discovery rollout changed before index continuation")
		}
		// A new ready generation with the same validated rollout starts
		// from the first page, with no old cursor or identity records.
		hint = nil
	}
	if hint == nil {
		hint = &sendDiscovery{key: key, source: source, walk: newThreadItemWalk()}
		if key.identities || indexAbsence {
			hint.identities = make(map[string]messageIdentityRecord)
		}
	} else {
		// Appended bytes may now belong to the retained proof. Future calls
		// must validate this newer prefix, not just the original file length.
		hint.source = source
		borrowed = hint.key.identities && !key.identities
		hint.key = key
	}
	// Malformed pages, identity conflicts and failed durable writes discard the
	// hint. Cancellation/transport failures keep only earlier completed pages.
	defer func() {
		if borrowed && !hint.match.found {
			// A head refresh without an exact match is still shared proof.
			// Its cursor may advance, but only a fresh completed check can
			// prove absence. A match keeps its exact adjacency checkpoint.
			hint.key = sendDiscoveryKey{identities: true}
		}
		var transport *TransportError
		if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) || errors.As(err, &transport) {
			c.saveSendDiscovery(threadID, hint)
		}
	}()
	// Warming an unchanged complete index needs no item page. Actual
	// discovery always takes the fresh head path below.
	if onePage && hint.negativeProven && hint.catchup == nil && hint.negativeSize == source.file.Size() {
		return hint, true, nil
	}
	for {
		if err := ctx.Err(); err != nil {
			return nil, false, err
		}
		stable := hint.match.done
		if !stable {
			stable, err = c.advanceSendDiscoveryPage(ctx, threadID, text, clientID, hint)
			if err != nil {
				return nil, false, err
			}
		}
		if stable {
			current, err := c.sendDiscoverySource(ctx, threadID)
			if err != nil {
				return nil, false, err
			}
			if !hint.source.valid(current) {
				return nil, false, errors.New("send discovery rollout changed during proof")
			}
			appended := current.file.Size() > hint.negativeSize
			hint.source = current
			if hint.match.found || !appended {
				if err := ctx.Err(); err != nil {
					return nil, false, err
				}
				hint.negativeProven = !hint.match.found
				return hint, true, nil
			}
			// Growth during proof needs another native head refresh. File size
			// alone cannot establish that an appended exact input is absent.
		}
		if onePage {
			return hint, false, nil
		}
	}
}

// A true result means the caller can check the final source. A false result
// means a page was committed but the backfill or head refresh still needs work.
func (c *Client) advanceSendDiscoveryPage(ctx context.Context, threadID, text, clientID string, hint *sendDiscovery) (bool, error) {
	if hint.complete {
		return c.catchupSendDiscovery(ctx, threadID, text, clientID, hint)
	}
	entries, next, err := c.nextThreadItems(ctx, threadID, &hint.walk)
	if err != nil {
		return false, err
	}
	if c.pageGeneration() != hint.source.generation {
		return false, errors.New("send discovery connection changed during proof")
	}
	match := hint.match
	for _, entry := range entries {
		stop, err := hint.visit(&match, entry, clientID, text)
		if err != nil {
			return false, err
		}
		if stop {
			break
		}
	}
	if hint.head.itemID == "" && len(entries) > 0 {
		hint.head = discoveryAnchor(entries[0])
	}
	source, err := c.checkpointSendDiscoverySource(hint.source)
	if err != nil {
		return false, err
	}
	hint.source = source
	hint.walk.commit(entries, next)
	hint.match = match
	if next == nil {
		hint.complete = true
		hint.match.done = hint.match.found
	}
	return hint.match.done, nil
}

// Refresh the head through the prior anchor. A canceled refresh retains its own
// completed-page cursor. Once caught up, refresh again through the new anchor;
// only a fresh unchanged head can authorize a complete negative.
func (c *Client) catchupSendDiscovery(ctx context.Context, threadID, text, clientID string, hint *sendDiscovery) (bool, error) {
	if hint.catchup == nil {
		hint.catchup = &sendDiscoveryCatchup{walk: newThreadItemWalk(), target: hint.head}
	}
	pass := hint.catchup
	headSize := hint.source.file.Size()
	entries, next, err := c.nextThreadItems(ctx, threadID, &pass.walk)
	if err != nil {
		return false, err
	}
	if c.pageGeneration() != hint.source.generation {
		return false, errors.New("send discovery connection changed during head refresh")
	}
	head := pass.head
	if head.itemID == "" && len(entries) > 0 {
		head = discoveryAnchor(entries[0])
	}
	match := hint.match
	reached := pass.targetReached
	indexedMatch := hint.identities != nil && !hint.key.identities
	for _, entry := range entries {
		anchor := discoveryAnchor(entry)
		if !reached {
			if anchor.itemID == pass.target.itemID {
				if anchor != pass.target {
					return false, errors.New("send discovery head anchor changed turn")
				}
				reached = true
			} else if _, exists := hint.walk.seenIDs[anchor.itemID]; exists {
				return false, errors.New("send discovery head anchor reordered")
			}
		}
		stop, err := hint.visit(&match, entry, clientID, text)
		if err != nil {
			return false, err
		}
		if stop || (reached && !(indexedMatch && match.found)) {
			break
		}
	}
	if !reached && next == nil && pass.target.itemID != "" && !match.done {
		return false, fmt.Errorf("send discovery head anchor %q disappeared", pass.target.itemID)
	}
	source, err := c.checkpointSendDiscoverySource(hint.source)
	if err != nil {
		return false, err
	}
	hint.source = source
	pass.walk.commit(entries, next)
	pass.head, pass.targetReached, hint.match = head, reached, match
	if match.done {
		return true, nil
	}
	// An exact input observed at the old anchor still needs its older
	// neighbor to classify Steer, even if the neighbor is on another page.
	if next != nil && (!reached || (indexedMatch && match.found)) {
		return false, nil
	}
	if next == nil && match.found {
		hint.match.done = true
		return true, nil
	}
	// Earlier completed catch-up pages belong to the newly proven prefix too.
	for id := range pass.walk.seenIDs {
		hint.walk.seenIDs[id] = struct{}{}
	}
	hint.head, hint.catchup = head, nil
	stable := head == pass.target
	if stable {
		hint.negativeSize = headSize
	}
	return stable, nil
}

// Queue-only identities still belong to ordinary send reconciliation. They are
// not an absent send, even when no history item has materialized yet.
func (c *Client) sendDiscoveryAttempt(threadID, clientID, text, action, optionsDigest string) (bool, error) {
	_, found, err := c.sendAttemptWithOptions(threadID, clientID, text, action, optionsDigest)
	if err != nil || found {
		return found, err
	}
	queued, err := c.queueAttempt(threadID, clientID, text)
	if err != nil {
		return false, err
	}
	if queued {
		return false, &UnknownSendOutcomeError{Err: errors.New("queued message requires send reconciliation")}
	}
	return false, nil
}

// Bind every completed page to its current append-only file prefix before its
// cursor can survive cancellation. Metadata/lineage is rechecked each call.
func (c *Client) checkpointSendDiscoverySource(source sendDiscoverySource) (sendDiscoverySource, error) {
	current := source
	var err error
	current.file, err = pageFile(source.path)
	if err != nil {
		return sendDiscoverySource{}, err
	}
	current.tail, err = pageRolloutTail(source.path, current.file.Size())
	if err != nil {
		return sendDiscoverySource{}, err
	}
	current.generation = c.pageGeneration()
	if !source.valid(current) {
		return sendDiscoverySource{}, errors.New("send discovery rollout changed before page checkpoint")
	}
	return current, nil
}
