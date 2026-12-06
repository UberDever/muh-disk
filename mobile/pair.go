package mobile

import "github.com/UberDever/muh-disk/internal/pairui"

// PairSession lives only while the pairing screen is active.
type PairSession struct{ session *pairui.Session }

func NewPairSession() (*PairSession, error) {
	s, err := pairui.Listen()
	if err != nil {
		return nil, err
	}
	return &PairSession{s}, nil
}
func (s *PairSession) Ticket() string              { return s.session.Ticket() }
func (s *PairSession) NextPrompt() (string, error) { return s.session.Next() }
func (s *PairSession) Answer(value string) error   { return s.session.Answer(value) }
func (s *PairSession) Close()                      { s.session.Close() }
