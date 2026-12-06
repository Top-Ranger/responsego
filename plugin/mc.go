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
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/Top-Ranger/responsego/helper"
	"github.com/Top-Ranger/responsego/registry"
	"github.com/Top-Ranger/responsego/translation"
)

func init() {
	err := registry.RegisterFeedbackPlugin(func() registry.FeedbackPlugin { return new(mc) }, "MultipleChoice")
	if err != nil {
		panic(err)
	}
}

const mcConfig = `
<h1>%s</h1>
<p><label for="MC">%s:</label> <input id="MC" type="text"></p>
<p class="hint"><label class="correct-label"><input type="checkbox" disabled> %s</label></p>
<div class="form-grid" id="MCGrid">
    <div class="option-cell"><input id="MC_1" type="text" aria-label="1"><label class="correct-label"><input type="checkbox" id="MC_correct_1"></label></div>
    <div class="option-cell"><input id="MC_2" type="text" aria-label="2"><label class="correct-label"><input type="checkbox" id="MC_correct_2"></label></div>
    <div class="option-cell"><input id="MC_3" type="text" aria-label="3"><label class="correct-label"><input type="checkbox" id="MC_correct_3"></label></div>
</div>
<p>
    <label for="MCAddCount">%s:</label> <input id="MCAddCount" type="number" min="1" max="96" value="3">
    <button type="button" onclick="mcAddOptions()">%s</button>
</p>
<p><button onclick="sendActivate('MultipleChoice', mcData())">%s</button></p>
<p><button onclick="saveElement('MultipleChoice', mcData(), '%s: '+document.getElementById('MC').value)">%s</button></p>
<script>
function mcNextIndex() {
	var i = 1;
	while(document.getElementById('MC_'+i) !== null) {
		i++;
	}
	return i;
}

function mcAddOptions() {
	var n = parseInt(document.getElementById('MCAddCount').value);
	if(isNaN(n) || n < 1) {
		n = 1;
	}
	if(n > 96) {
		n = 96;
	}
	var grid = document.getElementById('MCGrid');
	for(var k = 0; k < n; k++) {
		var idx = mcNextIndex();
		var cell = document.createElement('div');
		cell.className = 'option-cell';
		var inp = document.createElement('input');
		inp.type = 'text';
		inp.id = 'MC_'+idx;
		inp.setAttribute('aria-label', ''+idx);
		var lab = document.createElement('label');
		lab.className = 'correct-label';
		var cb = document.createElement('input');
		cb.type = 'checkbox';
		cb.id = 'MC_correct_'+idx;
		lab.appendChild(cb);
		cell.appendChild(inp);
		cell.appendChild(lab);
		grid.appendChild(cell);
	}
}

function mcData() {
	var d = {'q': document.getElementById('MC').value};
	var c = [];
	for(var i = 1; ; i++) {
		var e = document.getElementById('MC_'+i);
		if(e === null) {
			break;
		}
		d[''+i] = e.value;
		var cb = document.getElementById('MC_correct_'+i);
		if(cb !== null && cb.checked) {
			c.push(''+i);
		}
	}
	if(c.length > 0) {
		d['c'] = c.join(';');
	}
	return JSON.stringify(d);
}
</script>
`

const mcUser = `
<h1>{{.Question}}</h1>
<div class="answer-list{{if .AnyCorrect}} has_correct{{end}}">
{{range $i, $e := .Answers}}
    <label class="answer-row check-row" id="Question_cell_{{$i}}">
        <input type="checkbox" id="Question_check_{{$i}}" name="{{$i}}" value="checked">
        <span class="answer-text">{{$e}}</span>
    </label>
{{end}}
</div>
<p><button id="Question_button" onclick="sendData('MultipleChoice', collectChecks('Question')); lockChecks('Question', {{if .AnyCorrect}}[{{range $j, $c := .Correct}}{{if $c}}true{{else}}false{{end}},{{end}}]{{else}}null{{end}});">{{$.Translation.Submit}}</button></p>
<script>
lastAnswerFeedback = null;
</script>
`

var mcUserTemplate = template.Must(template.New("mcUser").Parse(mcUser))

type mcUserStruct struct {
	Question    string
	Answers     []string
	Correct     []bool
	AnyCorrect  bool
	Translation translation.Translation
}

const mcAdmin = `
<h1>{{.Question}}</h1>
<table>
{{range $i, $e := .Answers}}
    <tr>
        <td>{{if index $.Correct $i}}<span class="correct-mark">&#10003;</span> {{end}}{{$e.Question}}</td>
		<td>{{$e.Count}}</td>
	</tr>
{{end}}
	<tr>
        <td><em>{{.Translation.Submitted}}</em></td>
		<td><em>{{.Submitted}}</em></td>
	</tr>
	{{if .AnyCorrect}}
	<tr>
		<td><em>{{.Translation.Correct}}</em></td>
		<td><em>{{.CorrectCount}}</em></td>
	</tr>
	{{end}}
</table>
<p><button onclick="sendData('MultipleChoice', 'close')">{{.Translation.Finish}}</button></p>
`

var mcAdminTemplate = template.Must(template.New("mcAdmin").Parse(mcAdmin))

type mcAdminStruct struct {
	Question string
	Answers  []struct {
		Question string
		Count    int
	}
	Correct      []bool
	AnyCorrect   bool
	CorrectCount int
	Submitted    int
	Translation  translation.Translation
}

type mc struct {
	adminHTML  chan<- template.HTML
	userHTML   chan<- template.HTML
	adminInput <-chan []byte
	userInput  <-chan []byte
	ctx        context.Context
	cancel     context.CancelFunc

	Question        string
	QuestionAnswers []string
	AnswerCount     []int
	Correct         []bool
	CorrectCount    int
	NumberSubmitted int
	NumberChanged   bool
	AnswerLock      sync.Mutex
	Finished        bool
}

func (q *mc) ConfigHTML() (string, template.HTML) {
	tl := translation.GetDefaultTranslation()
	return tl.DisplayMultipleChoice, template.HTML(fmt.Sprintf(mcConfig, template.HTMLEscapeString(tl.DisplayMultipleChoice), template.HTMLEscapeString(tl.DisplayMultipleChoice), template.HTMLEscapeString(tl.Correct), template.HTMLEscapeString(tl.Amount), template.HTMLEscapeString(tl.AddOptions), template.HTMLEscapeString(tl.Activate), template.HTMLEscapeString(tl.DisplayMultipleChoice), template.HTMLEscapeString(tl.SaveElement)))
}

func (q *mc) AdminHTMLChannel(c chan<- template.HTML) {
	q.adminHTML = c
}

func (q *mc) UserHTMLChannel(c chan<- template.HTML) {
	q.userHTML = c
}

func (q *mc) ReceiveUserChannel(c <-chan []byte) {
	q.userInput = c
}

func (q *mc) ReceiveAdminChannel(c <-chan []byte) {
	q.adminInput = c
}

func (q *mc) Activate(b []byte) error {
	input := make(map[string]string)
	err := json.Unmarshal(b, &input)
	if err != nil {
		return err
	}

	q.Question = input["q"]
	if q.Question == "" {
		return fmt.Errorf("no question found")
	}

	marked := make(map[int]bool)
	if c, ok := input["c"]; ok {
		for _, s := range strings.Split(c, ";") {
			if i, err := strconv.Atoi(s); err == nil {
				marked[i] = true
			}
		}
	}

	type answerWithIndex struct {
		text string
		idx  int
	}
	var answers []answerWithIndex
	for i := 1; i <= 100; i++ {
		s, ok := input[fmt.Sprintf("%d", i)]
		if !ok {
			break
		}
		if s != "" {
			answers = append(answers, answerWithIndex{s, i})
		}
	}

	if len(answers) == 0 {
		return fmt.Errorf("no answers found")
	}

	q.QuestionAnswers = make([]string, len(answers))
	q.Correct = make([]bool, len(answers))
	for i, a := range answers {
		q.QuestionAnswers[i] = a.text
		q.Correct[i] = marked[a.idx]
	}

	q.AnswerCount = make([]int, len(q.QuestionAnswers))

	q.ctx = context.Background()
	q.ctx, q.cancel = context.WithCancel(q.ctx)
	go func() {
		td := mcUserStruct{
			Question:    q.Question,
			Answers:     q.QuestionAnswers,
			Correct:     q.Correct,
			AnyCorrect:  anyCorrect(q.Correct),
			Translation: translation.GetDefaultTranslation(),
		}
		var buf bytes.Buffer
		err := mcUserTemplate.Execute(&buf, td)
		if err != nil {
			log.Printf("error executing mcUser: %s", err.Error())
		}
		sendHTML(q.ctx, q.userHTML, template.HTML(buf.Bytes()))
	}()
	go func() {
		sendHTML(q.ctx, q.adminHTML, q.getAdminPage())
	}()

	go func() {
		done := q.ctx.Done()
		ticker := time.NewTicker(time.Second)
		defer ticker.Stop()
		for {
			select {
			case b := <-q.adminInput:
				q.AnswerLock.Lock()
				if string(b) == "close" && !q.Finished {
					q.Finished = true
					q.AnswerLock.Unlock()
					t := q.questionGetChart()
					sendHTML(q.ctx, q.adminHTML, t)
					sendHTML(q.ctx, q.userHTML, t)
				} else {
					q.AnswerLock.Unlock()
				}

			case b := <-q.userInput:
				split := strings.Split(string(b), ";")
				q.AnswerLock.Lock()
				if len(split) >= len(q.AnswerCount) {
					q.NumberSubmitted++
					q.NumberChanged = true
					allCorrect := true
					anyChecked := false
					for i := range q.AnswerCount {
						b, err := strconv.ParseBool(split[i])
						if err == nil && b {
							q.AnswerCount[i]++
							anyChecked = true
							if i < len(q.Correct) && !q.Correct[i] {
								allCorrect = false
							}
						} else if i < len(q.Correct) && q.Correct[i] {
							allCorrect = false
						}
					}
					if anyCorrect(q.Correct) && anyChecked && allCorrect {
						q.CorrectCount++
					}
				}
				q.AnswerLock.Unlock()
			case <-ticker.C:
				q.AnswerLock.Lock()
				finished := q.Finished
				changed := q.NumberChanged
				q.NumberChanged = false
				q.AnswerLock.Unlock()

				if !finished && changed {
					sendHTML(q.ctx, q.adminHTML, q.getAdminPage())
				}
			case <-done:
				return
			}
		}
	}()
	return nil
}

func (q *mc) GetLastHTMLUser() template.HTML {

	if q.Finished {
		return q.questionGetChart()
	}

	q.AnswerLock.Lock()
	defer q.AnswerLock.Unlock()

	td := mcUserStruct{
		Question:    q.Question,
		Answers:     q.QuestionAnswers,
		Correct:     q.Correct,
		AnyCorrect:  anyCorrect(q.Correct),
		Translation: translation.GetDefaultTranslation(),
	}
	var buf bytes.Buffer
	err := mcUserTemplate.Execute(&buf, td)
	if err != nil {
		log.Printf("error executing mcUser: %s", err.Error())
	}
	return template.HTML(buf.Bytes())
}

func (q *mc) GetLastHTMLAdmin() template.HTML {
	if q.Finished {
		return q.questionGetChart()
	}
	return q.getAdminPage()
}

func (q *mc) Deactivate() {
	if q.cancel != nil {
		q.cancel()
	}
}

func (q *mc) questionGetChart() template.HTML {
	q.AnswerLock.Lock()
	defer q.AnswerLock.Unlock()

	v := make([]helper.ChartValue, len(q.AnswerCount))

	for i := range q.AnswerCount {
		v[i].Label = q.QuestionAnswers[i]
		v[i].Value = float64(q.AnswerCount[i])
	}
	return helper.BarChart(v, "Question_chart", q.Question, q.Correct)
}

func (q *mc) getAdminPage() template.HTML {
	q.AnswerLock.Lock()
	defer q.AnswerLock.Unlock()

	td := mcAdminStruct{
		Question: q.Question,
		Answers: make([]struct {
			Question string
			Count    int
		}, 0, len(q.QuestionAnswers)),
		Correct:      q.Correct,
		AnyCorrect:   anyCorrect(q.Correct),
		CorrectCount: q.CorrectCount,
		Submitted:    q.NumberSubmitted,
		Translation:  translation.GetDefaultTranslation(),
	}
	for i := range q.AnswerCount {
		td.Answers = append(td.Answers, struct {
			Question string
			Count    int
		}{q.QuestionAnswers[i], q.AnswerCount[i]})
	}

	var buf bytes.Buffer
	err := mcAdminTemplate.Execute(&buf, td)
	if err != nil {
		log.Printf("error executing mcAdmin: %s", err.Error())
	}
	return template.HTML(buf.Bytes())
}

type mcResultStruct struct {
	Question        string
	QuestionAnswers []string
	AnswerCount     []int
	Correct         []bool
	CorrectCount    int
	Submitted       int
}

func (q *mc) GetAdminDownload() []byte {
	q.AnswerLock.Lock()
	defer q.AnswerLock.Unlock()

	b, err := json.Marshal(mcResultStruct{Question: q.Question, QuestionAnswers: q.QuestionAnswers, AnswerCount: q.AnswerCount, Correct: q.Correct, CorrectCount: q.CorrectCount, Submitted: q.NumberSubmitted})
	if err != nil {
		return []byte(err.Error())
	}
	return b
}
