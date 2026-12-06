// SPDX-License-Identifier: Apache-2.0
// Copyright 2020,2023,2025 Marcus Soll
//
// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.
// You may obtain a copy of the License at
//
//	  http://www.apache.org/licenses/LICENSE-2.0
//
// Unless required by applicable law or agreed to in writing, software
// distributed under the License is distributed on an "AS IS" BASIS,
// WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
// See the License for the specific language governing permissions and
// limitations under the License.

package plugin

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"html/template"
	"log"
	"sort"
	"strconv"
	"sync"
	"time"

	"github.com/Top-Ranger/responsego/helper"
	"github.com/Top-Ranger/responsego/registry"
	"github.com/Top-Ranger/responsego/translation"
)

func init() {
	err := registry.RegisterFeedbackPlugin(func() registry.FeedbackPlugin { return new(timeQuestion) }, "TimeQuestion")
	if err != nil {
		panic(err)
	}
}

const timeQuestionConfig = `
<h1>%s</h1>
<p><label for="TimeQuestion">%s:</label> <input id="TimeQuestion" type="text"></p>
<p><label for="TimeQuestionPrecision">%s:</label> <input id="TimeQuestionPrecision" type="number" min="1" max="60" value="1"> %s</p>
<p><label for="TimeQuestionCorrectValue">%s:</label> <input id="TimeQuestionCorrectValue" type="time"> <label class="correct-label"><input type="checkbox" id="TimeQuestionCorrect"> %s</label></p>
<p><button onclick="sendActivate('TimeQuestion', timeQuestionData())">%s</button></p>
<p><button onclick="saveElement('TimeQuestion', timeQuestionData(), '%s: '+document.getElementById('TimeQuestion').value)">%s</button></p>
<script>
function timeQuestionData() {
	var d = {'q': document.getElementById('TimeQuestion').value, 'p': document.getElementById('TimeQuestionPrecision').value};
	if(document.getElementById('TimeQuestionCorrect').checked) {
		d['c'] = document.getElementById('TimeQuestionCorrectValue').value;
	}
	return JSON.stringify(d);
}
</script>
`

const timeQuestionUser = `
<h1>{{.Question}}</h1>
<p>{{$.Translation.DisplayTimeQuestion}}: <input id="timeQuestionInput" type="time" oninput="document.getElementById('timeQuestionButton').disabled = document.getElementById('timeQuestionInput').value == ''">
<button id="timeQuestionButton" onclick="if(!document.getElementById('timeQuestionInput').reportValidity()){return;};sendData('TimeQuestion',document.getElementById('timeQuestionInput').value);timeCheck({{if .HasCorrect}}'{{.CorrectValue}}'{{else}}null{{end}}, {{.PrecisionMinutes}});document.getElementById('timeQuestionInput').disabled=true;document.getElementById('timeQuestionButton').disabled=true;" disabled>{{$.Translation.Submit}}</button></p>
<p id="timeFeedback" class="feedback{{if .HasCorrect}} has_correct{{end}}"></p>
<script>
lastAnswerFeedback = null;
window.timeCheck = function(timeCorrect, timePrecision) {
	var f = document.getElementById('timeFeedback');
	if(timeCorrect === null) {
		return;
	}
	var v = document.getElementById('timeQuestionInput').value;
	var ok = false;
	var vm = v.split(':');
	var cm = timeCorrect.split(':');
	if(vm.length === 2 && cm.length === 2 && timePrecision > 0) {
		var vMin = Math.floor((parseInt(vm[0], 10) * 60 + parseInt(vm[1], 10)) / timePrecision) * timePrecision;
		var cMin = parseInt(cm[0], 10) * 60 + parseInt(cm[1], 10);
		ok = (vMin === cMin);
	} else {
		ok = (v === timeCorrect);
	}
	if(ok) {
		f.textContent = '\u2713';
		f.className = 'feedback correct-text';
		lastAnswerFeedback = true;
	} else {
		f.textContent = '\u2717';
		f.className = 'feedback wrong-text';
		lastAnswerFeedback = false;
	}
	showAnswerFeedback();
}
</script>
`

var timeQuestionUserTemplate = template.Must(template.New("timeQuestionUser").Parse(timeQuestionUser))

type timeQuestionUserStruct struct {
	Question         string
	HasCorrect       bool
	CorrectValue     string
	PrecisionMinutes int
	Translation      translation.Translation
}

const timeQuestionAdmin = `
<h1>{{.Question}}</h1>
<table>
{{range $i, $e := .Answers}}
    <tr>
        <td>{{if $e.Correct}}<span class="correct-mark">&#10003;</span> {{end}}{{$e.Question}}</td>
		<td>{{$e.Count}}</td>
	</tr>
{{end}}
	<tr>
		<td><em>{{.Translation.Submitted}}</em></td>
		<td><em>{{.Submitted}}</em></td>
	</tr>
	{{if .HasCorrect}}
	<tr>
		<td><em>{{.Translation.Correct}}</em></td>
		<td><em>{{.CorrectCount}}</em></td>
	</tr>
	{{end}}
</table>
<p><button onclick="sendData('TimeQuestion', 'close')">{{.Translation.Finish}}</button></p>
`

var timeQuestionAdminTemplate = template.Must(template.New("timeQuestionAdmin").Parse(timeQuestionAdmin))

type timeQuestionAdminStruct struct {
	Question string
	Answers  []struct {
		Question string
		Count    int
		Correct  bool
	}
	HasCorrect   bool
	CorrectCount int
	Submitted    int
	Translation  translation.Translation
}

type timeQuestion struct {
	adminHTML  chan<- template.HTML
	userHTML   chan<- template.HTML
	adminInput <-chan []byte
	userInput  <-chan []byte
	ctx        context.Context
	cancel     context.CancelFunc

	Question            string
	Precision           time.Duration
	TimeQuestionAnswers map[time.Time]int
	HasCorrect          bool
	CorrectTime         time.Time
	CorrectCount        int
	NumberSubmitted     int
	TimeQuestionChanged bool
	AnswerLock          sync.Mutex
	Finished            bool
}

func (n *timeQuestion) ConfigHTML() (string, template.HTML) {
	tl := translation.GetDefaultTranslation()
	return tl.DisplayTimeQuestion, template.HTML(fmt.Sprintf(timeQuestionConfig, template.HTMLEscapeString(tl.DisplayTimeQuestion), template.HTMLEscapeString(tl.DisplayQuestion), template.HTMLEscapeString(tl.Precision), template.HTMLEscapeString(tl.Minutes), template.HTMLEscapeString(tl.Correct), template.HTMLEscapeString(tl.Correct), template.HTMLEscapeString(tl.Activate), template.HTMLEscapeString(tl.DisplayTimeQuestion), template.HTMLEscapeString(tl.SaveElement)))
}

func (n *timeQuestion) AdminHTMLChannel(c chan<- template.HTML) {
	n.adminHTML = c
}

func (n *timeQuestion) UserHTMLChannel(c chan<- template.HTML) {
	n.userHTML = c
}

func (n *timeQuestion) ReceiveUserChannel(c <-chan []byte) {
	n.userInput = c
}

func (n *timeQuestion) ReceiveAdminChannel(c <-chan []byte) {
	n.adminInput = c
}

func (n *timeQuestion) Activate(b []byte) error {
	input := make(map[string]string)
	err := json.Unmarshal(b, &input)
	if err != nil {
		return err
	}

	n.Question = input["q"]
	if n.Question == "" {
		return fmt.Errorf("no question found")
	}

	precision := input["p"]
	if precision == "" {
		return fmt.Errorf("no precision found")
	}

	p, err := strconv.Atoi(precision)
	if err != nil {
		return fmt.Errorf("can not parse precision: %w", err)
	}

	n.Precision = time.Duration(p) * time.Minute

	n.HasCorrect = false
	if c, ok := input["c"]; ok && c != "" {
		if t, err := time.Parse("15:04", c); err == nil {
			n.HasCorrect = true
			n.CorrectTime = t.Truncate(n.Precision)
		}
	}

	n.TimeQuestionAnswers = make(map[time.Time]int)

	n.ctx = context.Background()
	n.ctx, n.cancel = context.WithCancel(n.ctx)
	go func() {
		td := timeQuestionUserStruct{
			Question:         n.Question,
			HasCorrect:       n.HasCorrect,
			CorrectValue:     fmt.Sprintf("%02d:%02d", n.CorrectTime.Hour(), n.CorrectTime.Minute()),
			PrecisionMinutes: int(n.Precision / time.Minute),
			Translation:      translation.GetDefaultTranslation(),
		}
		var buf bytes.Buffer
		err := timeQuestionUserTemplate.Execute(&buf, td)
		if err != nil {
			log.Printf("error executing timeQuestionUser: %s", err.Error())
		}
		sendHTML(n.ctx, n.userHTML, template.HTML(buf.Bytes()))
	}()
	go func() {
		sendHTML(n.ctx, n.adminHTML, n.getAdminPage())
	}()

	go func() {
		done := n.ctx.Done()
		ticker := time.NewTicker(time.Second)
		defer ticker.Stop()
		for {
			select {
			case b := <-n.adminInput:
				n.AnswerLock.Lock()
				if string(b) == "close" && !n.Finished {
					n.Finished = true
					n.AnswerLock.Unlock()
					t := n.timeQuestionGetChart()
					sendHTML(n.ctx, n.adminHTML, t)
					sendHTML(n.ctx, n.userHTML, t)
				} else {
					n.AnswerLock.Unlock()
				}

			case b := <-n.userInput:
				t, err := time.Parse("15:04", string(b))
				if err == nil {
					t = t.Truncate(n.Precision)
					n.AnswerLock.Lock()
					n.TimeQuestionAnswers[t]++
					n.NumberSubmitted++
					n.TimeQuestionChanged = true
					if n.isCorrect(t) {
						n.CorrectCount++
					}
					n.AnswerLock.Unlock()
				}

			case <-ticker.C:
				n.AnswerLock.Lock()
				finished := n.Finished
				changed := n.TimeQuestionChanged
				n.TimeQuestionChanged = false
				n.AnswerLock.Unlock()

				if !finished && changed {
					sendHTML(n.ctx, n.adminHTML, n.getAdminPage())
				}
			case <-done:
				return
			}
		}
	}()
	return nil
}

func (n *timeQuestion) GetLastHTMLUser() template.HTML {

	if n.Finished {
		return n.timeQuestionGetChart()
	}

	n.AnswerLock.Lock()
	defer n.AnswerLock.Unlock()

	td := timeQuestionUserStruct{
		Question:         n.Question,
		HasCorrect:       n.HasCorrect,
		CorrectValue:     fmt.Sprintf("%02d:%02d", n.CorrectTime.Hour(), n.CorrectTime.Minute()),
		PrecisionMinutes: int(n.Precision / time.Minute),
		Translation:      translation.GetDefaultTranslation(),
	}
	var buf bytes.Buffer
	err := timeQuestionUserTemplate.Execute(&buf, td)
	if err != nil {
		log.Printf("error executing timeQuestionUser: %s", err.Error())
	}
	return template.HTML(buf.Bytes())
}

func (n *timeQuestion) GetLastHTMLAdmin() template.HTML {
	if n.Finished {
		return n.timeQuestionGetChart()
	}
	return n.getAdminPage()
}

func (n *timeQuestion) Deactivate() {
	if n.cancel != nil {
		n.cancel()
	}
}

func (n *timeQuestion) timeQuestionGetChart() template.HTML {
	n.AnswerLock.Lock()
	defer n.AnswerLock.Unlock()

	keys := make([]time.Time, 0, len(n.TimeQuestionAnswers))
	for k := range n.TimeQuestionAnswers {
		keys = append(keys, k)
	}

	sort.Slice(keys, func(i, j int) bool { return keys[i].Before(keys[j]) })

	v := make([]helper.ChartValue, len(keys))
	correct := make([]bool, len(keys))

	for i := range keys {
		v[i].Label = fmt.Sprintf("%02d:%02d", keys[i].Hour(), keys[i].Minute())
		v[i].Value = float64(n.TimeQuestionAnswers[keys[i]])
		correct[i] = n.isCorrect(keys[i])
	}
	return helper.BarChart(v, "timeQuestionChart", n.Question, correct)
}

func (n *timeQuestion) getAdminPage() template.HTML {
	n.AnswerLock.Lock()
	defer n.AnswerLock.Unlock()

	keys := make([]time.Time, 0, len(n.TimeQuestionAnswers))
	for k := range n.TimeQuestionAnswers {
		keys = append(keys, k)
	}

	sort.Slice(keys, func(i, j int) bool { return keys[i].Before(keys[j]) })

	td := timeQuestionAdminStruct{
		Question: n.Question,
		Answers: make([]struct {
			Question string
			Count    int
			Correct  bool
		}, 0, len(n.TimeQuestionAnswers)),
		HasCorrect:   n.HasCorrect,
		CorrectCount: n.CorrectCount,
		Submitted:    n.NumberSubmitted,
		Translation:  translation.GetDefaultTranslation(),
	}
	for i := range keys {
		td.Answers = append(td.Answers, struct {
			Question string
			Count    int
			Correct  bool
		}{fmt.Sprintf("%02d:%02d", keys[i].Hour(), keys[i].Minute()), n.TimeQuestionAnswers[keys[i]], n.isCorrect(keys[i])})
	}

	var buf bytes.Buffer
	err := timeQuestionAdminTemplate.Execute(&buf, td)
	if err != nil {
		log.Printf("error executing timeQuestionAdmin: %s", err.Error())
	}
	return template.HTML(buf.Bytes())
}

func (n *timeQuestion) isCorrect(t time.Time) bool {
	if !n.HasCorrect {
		return false
	}
	return t.Equal(n.CorrectTime)
}

type timeQuestionResultStruct struct {
	Answers      map[string]int
	HasCorrect   bool
	CorrectValue string
	CorrectCount int
}

func (n *timeQuestion) GetAdminDownload() []byte {
	n.AnswerLock.Lock()
	defer n.AnswerLock.Unlock()

	answers := make(map[string]int, len(n.TimeQuestionAnswers))
	for k, v := range n.TimeQuestionAnswers {
		answers[fmt.Sprintf("%02d:%02d", k.Hour(), k.Minute())] = v
	}
	b, err := json.Marshal(timeQuestionResultStruct{Answers: answers, HasCorrect: n.HasCorrect, CorrectValue: fmt.Sprintf("%02d:%02d", n.CorrectTime.Hour(), n.CorrectTime.Minute()), CorrectCount: n.CorrectCount})
	if err != nil {
		return []byte(err.Error())
	}
	return b
}
