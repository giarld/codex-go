package proxy

import (
	"bufio"
	"bytes"
	"errors"
	"io"
	"net/http"
)

const maxEvent = 8 << 20

// Buffer at most one event, including multiline data. Comments are heartbeat
// traffic and must arrive even if the next event is minutes away.
func stream(w http.ResponseWriter, src io.Reader, slug string, measure *measurement, recorder *originRecorder) error {
	reader := bufio.NewReaderSize(src, 32<<10)
	ctrl := http.NewResponseController(w)
	var event []byte
	for {
		line, err := reader.ReadSlice('\n')
		if len(event)+len(line) > maxEvent {
			return errors.New("event exceeds limit")
		}
		event = append(event, line...)
		if err == bufio.ErrBufferFull {
			continue
		}
		if err != nil && err != io.EOF {
			return err
		}
		blank := bytes.Equal(line, []byte("\n")) || bytes.Equal(line, []byte("\r\n"))
		if blank || err == io.EOF || (len(event) == len(line) && len(line) > 0 && line[0] == ':') {
			if len(event) > 0 {
				if _, e := w.Write(rewriteEvent(event, slug, measure, recorder)); e != nil {
					return e
				}
				if e := ctrl.Flush(); e != nil {
					return e
				}
				event = event[:0]
			}
		}
		if err == io.EOF {
			return nil
		}
	}
}

func rewriteEvent(event []byte, slug string, measure *measurement, recorder *originRecorder) []byte {
	if !bytes.Contains(event, []byte("model")) && !bytes.Contains(event, []byte("\\u")) && !hasStats(event) &&
		!bytes.Contains(event, []byte("response.output_item.done")) && !measure.hasQuotaFrame(event) && !measure.needsTiming(event) && recorder.grantImage == nil {
		return event
	}
	data, other := eventData(event)
	if len(data) == 0 {
		return event
	}
	measure.observe(data, true)
	if measure.quota != nil && linkedQuotaFrame(data) {
		return nil
	}
	if measure.failed {
		return event
	}
	recorder.observe(data, true)
	result := restoreModel(data, slug)
	if bytes.Equal(data, result) {
		return event
	}
	out := append(other, "data: "...)
	// mapObject may preserve whitespace inside a multiline data field.
	out = append(out, bytes.ReplaceAll(result, []byte("\n"), []byte("\ndata: "))...)
	return append(out, '\n', '\n')
}

func eventData(event []byte) (data, other []byte) {
	for line := range bytes.SplitAfterSeq(event, []byte("\n")) {
		if rest, ok := bytes.CutPrefix(line, []byte("data:")); ok {
			data = append(data, bytes.TrimPrefix(bytes.TrimRight(rest, "\r\n"), []byte(" "))...)
			data = append(data, '\n')
		} else if len(bytes.TrimRight(line, "\r\n")) > 0 {
			other = append(other, line...)
		}
	}
	return data, other
}
