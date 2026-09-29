package queue

import (
	"fmt"
	"math/rand"
	"sync"
	"time"
)

// Track represents a single song in the queue
type Track struct {
	Title       string
	URL         string // YouTube page URL
	StreamURL   string // Direct audio stream URL (populated when about to play)
	Duration    string // e.g. "3:45"
	Thumbnail   string
	RequestedBy string // Discord username who requested it
}

// LoopMode controls the queue repeat behaviour
type LoopMode int

const (
	LoopOff   LoopMode = iota // No looping
	LoopTrack                 // Repeat current track
	LoopQueue                 // Repeat entire queue
)

func (l LoopMode) String() string {
	switch l {
	case LoopTrack:
		return "Track"
	case LoopQueue:
		return "Queue"
	default:
		return "Off"
	}
}

// Queue is a thread-safe FIFO queue for tracks
type Queue struct {
	mu       sync.RWMutex
	tracks   []*Track
	current  int
	loopMode LoopMode
	maxSize  int
	rng      *rand.Rand
}

// New creates a new Queue with the given max size
func New(maxSize int) *Queue {
	return &Queue{
		tracks:  make([]*Track, 0),
		current: -1,
		maxSize: maxSize,
		rng:     rand.New(rand.NewSource(time.Now().UnixNano())),
	}
}

// Add appends a track to the end of the queue
func (q *Queue) Add(t *Track) error {
	q.mu.Lock()
	defer q.mu.Unlock()

	if len(q.tracks) >= q.maxSize {
		return fmt.Errorf("queue is full (max %d tracks)", q.maxSize)
	}
	q.tracks = append(q.tracks, t)
	return nil
}

// AddFront inserts a track to be played next (after current)
func (q *Queue) AddFront(t *Track) error {
	q.mu.Lock()
	defer q.mu.Unlock()

	if len(q.tracks) >= q.maxSize {
		return fmt.Errorf("queue is full (max %d tracks)", q.maxSize)
	}

	insertAt := q.current + 1
	if insertAt < 0 {
		insertAt = 0
	}
	if insertAt > len(q.tracks) {
		insertAt = len(q.tracks)
	}

	q.tracks = append(q.tracks, nil)
	copy(q.tracks[insertAt+1:], q.tracks[insertAt:])
	q.tracks[insertAt] = t
	return nil
}

// Next advances the pointer and returns the next track to play.
// Returns nil if the queue is exhausted.
func (q *Queue) Next() *Track {
	q.mu.Lock()
	defer q.mu.Unlock()

	if len(q.tracks) == 0 {
		return nil
	}

	switch q.loopMode {
	case LoopTrack:
		if q.current >= 0 && q.current < len(q.tracks) {
			return q.tracks[q.current]
		}
		q.current = 0
		return q.tracks[0]

	case LoopQueue:
		q.current = (q.current + 1) % len(q.tracks)
		return q.tracks[q.current]

	default:
		// Normal mode
		if q.current+1 < len(q.tracks) {
			q.current++
			return q.tracks[q.current]
		}
		// Queue exhausted, stay at end
		return nil
	}
}

// Current returns the currently playing track without advancing
func (q *Queue) Current() *Track {
	q.mu.RLock()
	defer q.mu.RUnlock()

	if q.current < 0 || q.current >= len(q.tracks) {
		return nil
	}
	return q.tracks[q.current]
}

// StartFirst sets current to 0 and returns the first track
func (q *Queue) StartFirst() *Track {
	q.mu.Lock()
	defer q.mu.Unlock()

	if len(q.tracks) == 0 {
		return nil
	}
	q.current = 0
	return q.tracks[0]
}

// Remove removes a track at position (1-based index in upcoming tracks)
func (q *Queue) Remove(pos int) (*Track, error) {
	q.mu.Lock()
	defer q.mu.Unlock()

	upcomingCount := len(q.tracks) - (q.current + 1)
	if pos < 1 || pos > upcomingCount {
		return nil, fmt.Errorf("position %d is out of range (upcoming: %d)", pos, upcomingCount)
	}

	idx := q.current + pos
	removed := q.tracks[idx]
	q.tracks = append(q.tracks[:idx], q.tracks[idx+1:]...)
	return removed, nil
}

// Move moves a track from one position to another (1-based in upcoming tracks)
func (q *Queue) Move(from, to int) error {
	q.mu.Lock()
	defer q.mu.Unlock()

	upcomingCount := len(q.tracks) - (q.current + 1)
	if from < 1 || from > upcomingCount {
		return fmt.Errorf("from position %d is out of range (upcoming: %d)", from, upcomingCount)
	}
	if to < 1 || to > upcomingCount {
		return fmt.Errorf("to position %d is out of range (upcoming: %d)", to, upcomingCount)
	}

	fromIdx := q.current + from
	toIdx := q.current + to

	track := q.tracks[fromIdx]
	q.tracks = append(q.tracks[:fromIdx], q.tracks[fromIdx+1:]...)

	if toIdx > fromIdx {
		toIdx--
	}
	q.tracks = append(q.tracks, nil)
	copy(q.tracks[toIdx+1:], q.tracks[toIdx:])
	q.tracks[toIdx] = track
	return nil
}

// Shuffle randomizes the upcoming (not-yet-played) tracks
func (q *Queue) Shuffle() {
	q.mu.Lock()
	defer q.mu.Unlock()

	start := q.current + 1
	if start >= len(q.tracks)-1 {
		return // 0 or 1 upcoming track, nothing to shuffle
	}

	upcoming := q.tracks[start:]
	q.rng.Shuffle(len(upcoming), func(i, j int) {
		upcoming[i], upcoming[j] = upcoming[j], upcoming[i]
	})
}

// Clear removes all tracks after current (clears upcoming queue)
func (q *Queue) Clear() {
	q.mu.Lock()
	defer q.mu.Unlock()

	if q.current >= 0 && q.current < len(q.tracks) {
		q.tracks = q.tracks[:q.current+1]
	} else {
		q.tracks = make([]*Track, 0)
		q.current = -1
	}
}

// ClearAll removes every track and resets state
func (q *Queue) ClearAll() {
	q.mu.Lock()
	defer q.mu.Unlock()

	q.tracks = make([]*Track, 0)
	q.current = -1
}

// Upcoming returns the upcoming tracks (not including current)
func (q *Queue) Upcoming() []*Track {
	q.mu.RLock()
	defer q.mu.RUnlock()

	start := q.current + 1
	if start >= len(q.tracks) {
		return nil
	}
	result := make([]*Track, len(q.tracks)-start)
	copy(result, q.tracks[start:])
	return result
}

// Len returns the total number of tracks in the queue
func (q *Queue) Len() int {
	q.mu.RLock()
	defer q.mu.RUnlock()
	return len(q.tracks)
}

// IsEmpty returns true if the queue has no tracks
func (q *Queue) IsEmpty() bool {
	q.mu.RLock()
	defer q.mu.RUnlock()
	return len(q.tracks) == 0
}

// SetLoop changes the loop mode
func (q *Queue) SetLoop(mode LoopMode) {
	q.mu.Lock()
	defer q.mu.Unlock()
	q.loopMode = mode
}

// GetLoop returns the current loop mode
func (q *Queue) GetLoop() LoopMode {
	q.mu.RLock()
	defer q.mu.RUnlock()
	return q.loopMode
}
