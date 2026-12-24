package notify

import (
	"encoding/json"
	"unicode/utf8"
)

func trimEventPayload(n notifyNotification) (any, error) {
	payload := notifyEventPayloadFromNotification(n)
	raw, err := json.Marshal(payload)
	if err != nil {
		return nil, err
	}
	if len(raw) <= eventPayloadLimit {
		return payload, nil
	}

	payload.DetailsOmitted = true
	fitted, ok, err := fitEventText(payload, payload.Text)
	if err != nil {
		return nil, err
	}
	if ok {
		return fitted, nil
	}

	text := payload.Text
	payload.Text = ""
	payload.Anomalies = nil
	payload.ClosedAnomalies = nil
	fitted, ok, err = fitEventText(payload, text)
	if err != nil {
		return nil, err
	}
	if ok {
		return fitted, nil
	}

	minimal := notifyEventMinimalPayload{
		Number:         payload.Number,
		At:             payload.At,
		Event:          payload.Event,
		DetailsOmitted: true,
	}
	if _, err := json.Marshal(minimal); err != nil {
		return nil, err
	}
	return minimal, nil
}

// fitEventText finds the longest rune-boundary prefix of text that fits the
// payload within eventPayloadLimit once marshaled. It reports ok=false when
// even the empty prefix does not fit.
func fitEventText(base notifyEventPayload, text string) (notifyEventPayload, bool, error) {
	base.Text = ""
	raw, err := json.Marshal(base)
	if err != nil {
		return base, false, err
	}
	if len(raw) > eventPayloadLimit {
		return base, false, nil
	}

	boundaries := []int{0}
	for i := 0; i < len(text); {
		_, size := utf8.DecodeRuneInString(text[i:])
		i += size
		boundaries = append(boundaries, i)
	}

	best := 0
	lo, hi := 1, len(boundaries)-1
	for lo <= hi {
		mid := (lo + hi) / 2
		candidate := base
		candidate.Text = text[:boundaries[mid]]
		encoded, err := json.Marshal(candidate)
		if err != nil {
			return base, false, err
		}
		if len(encoded) <= eventPayloadLimit {
			best = mid
			lo = mid + 1
		} else {
			hi = mid - 1
		}
	}
	base.Text = text[:boundaries[best]]
	return base, true, nil
}
