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
	err := registry.RegisterFeedbackPlugin(func() registry.FeedbackPlugin { return new(number) }, "Number")
	if err != nil {
		panic(err)
	}
}

const numberConfig = `
<h1>%s</h1>
<p><label for="Number">%s:</label> <input id="Number" type="text"></p>
<p><label for="NumberCorrectValue">%s:</label> <input id="NumberCorrectValue" type="number"> <label class="correct-label"><input type="checkbox" id="NumberCorrect"> %s</label></p>
<p><button onclick="sendActivate('Number', numberData())">%s</button></p>
<p><button onclick="saveElement('Number', numberData(), '%s: '+document.getElementById('Number').value)">%s</button></p>
<script>
function numberData() {
	var d = {'q': document.getElementById('Number').value};
	if(document.getElementById('NumberCorrect').checked) {
		d['c'] = document.getElementById('NumberCorrectValue').value;
	}
	return JSON.stringify(d);
}
</script>
`

const numberUser = `
<h1>{{.Question}}</h1>
<p>{{$.Translation.DisplayNumber}}: <input id="numberInput" type="number" oninput="document.getElementById('numberButton').disabled = document.getElementById('numberInput').value == ''">
<button id="numberButton" onclick="if(!document.getElementById('numberInput').reportValidity()){return;};sendData('Number',document.getElementById('numberInput').value);numberCheck({{if .HasCorrect}}'{{.CorrectValue}}'{{else}}null{{end}});document.getElementById('numberInput').disabled=true;document.getElementById('numberButton').disabled=true;" disabled>{{$.Translation.Submit}}</button></p>
<p id="numberFeedback" class="feedback{{if .HasCorrect}} has_correct{{end}}"></p>
<script>
lastAnswerFeedback = null;
window.numberCheck = function(numberCorrect) {
	var f = document.getElementById('numberFeedback');
	if(numberCorrect === null) {
		return;
	}
	var v = document.getElementById('numberInput').value;
	var a = parseFloat(v);
	var b = parseFloat(numberCorrect);
	var ok = false;
	if(!isNaN(a) && !isNaN(b)) {
		ok = (a === b);
	} else {
		ok = (v === numberCorrect);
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

var numberUserTemplate = template.Must(template.New("numberUser").Parse(numberUser))

type numberUserStruct struct {
	Question     string
	HasCorrect   bool
	CorrectValue string
	Translation  translation.Translation
}

const numberAdmin = `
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
<p><button onclick="sendData('Number', 'close')">{{.Translation.Finish}}</button></p>
`

var numberAdminTemplate = template.Must(template.New("numberAdmin").Parse(numberAdmin))

type numberAdminStruct struct {
	Question string
	Answers  []struct {
		Question int
		Count    int
		Correct  bool
	}
	HasCorrect   bool
	CorrectCount int
	Submitted    int
	Translation  translation.Translation
}

type number struct {
	adminHTML  chan<- template.HTML
	userHTML   chan<- template.HTML
	adminInput <-chan []byte
	userInput  <-chan []byte
	ctx        context.Context
	cancel     context.CancelFunc

	Question        string
	NumberAnswers   map[int]int
	HasCorrect      bool
	CorrectValue    string
	CorrectCount    int
	NumberSubmitted int
	NumberChanged   bool
	AnswerLock      sync.Mutex
	Finished        bool
}

func (n *number) ConfigHTML() (string, template.HTML) {
	tl := translation.GetDefaultTranslation()
	return tl.DisplayNumber, template.HTML(fmt.Sprintf(numberConfig, template.HTMLEscapeString(tl.DisplayNumber), template.HTMLEscapeString(tl.DisplayQuestion), template.HTMLEscapeString(tl.Correct), template.HTMLEscapeString(tl.Correct), template.HTMLEscapeString(tl.Activate), template.HTMLEscapeString(tl.DisplayNumber), template.HTMLEscapeString(tl.SaveElement)))
}

func (n *number) AdminHTMLChannel(c chan<- template.HTML) {
	n.adminHTML = c
}

func (n *number) UserHTMLChannel(c chan<- template.HTML) {
	n.userHTML = c
}

func (n *number) ReceiveUserChannel(c <-chan []byte) {
	n.userInput = c
}

func (n *number) ReceiveAdminChannel(c <-chan []byte) {
	n.adminInput = c
}

func (n *number) Activate(b []byte) error {
	input := make(map[string]string)
	err := json.Unmarshal(b, &input)
	if err != nil {
		return err
	}

	n.Question = input["q"]
	if n.Question == "" {
		return fmt.Errorf("no question found")
	}

	n.HasCorrect = false
	n.CorrectValue = ""
	if c, ok := input["c"]; ok && c != "" {
		n.HasCorrect = true
		n.CorrectValue = c
	}

	n.NumberAnswers = make(map[int]int)

	n.ctx = context.Background()
	n.ctx, n.cancel = context.WithCancel(n.ctx)
	go func() {
		td := numberUserStruct{
			Question:     n.Question,
			HasCorrect:   n.HasCorrect,
			CorrectValue: n.CorrectValue,
			Translation:  translation.GetDefaultTranslation(),
		}
		var buf bytes.Buffer
		err := numberUserTemplate.Execute(&buf, td)
		if err != nil {
			log.Printf("error executing numberUser: %s", err.Error())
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
					t := n.numberGetChart()
					sendHTML(n.ctx, n.adminHTML, t)
					sendHTML(n.ctx, n.userHTML, t)
				} else {
					n.AnswerLock.Unlock()
				}

			case b := <-n.userInput:
				i, err := strconv.Atoi(string(b))
				if err == nil {
					n.AnswerLock.Lock()
					n.NumberAnswers[i]++
					n.NumberSubmitted++
					n.NumberChanged = true
					if n.isCorrect(string(b)) {
						n.CorrectCount++
					}
					n.AnswerLock.Unlock()
				}

			case <-ticker.C:
				n.AnswerLock.Lock()
				finished := n.Finished
				changed := n.NumberChanged
				n.NumberChanged = false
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

func (n *number) GetLastHTMLUser() template.HTML {

	if n.Finished {
		return n.numberGetChart()
	}

	n.AnswerLock.Lock()
	defer n.AnswerLock.Unlock()

	td := numberUserStruct{
		Question:     n.Question,
		HasCorrect:   n.HasCorrect,
		CorrectValue: n.CorrectValue,
		Translation:  translation.GetDefaultTranslation(),
	}
	var buf bytes.Buffer
	err := numberUserTemplate.Execute(&buf, td)
	if err != nil {
		log.Printf("error executing numberUser: %s", err.Error())
	}
	return template.HTML(buf.Bytes())
}

func (n *number) GetLastHTMLAdmin() template.HTML {
	if n.Finished {
		return n.numberGetChart()
	}
	return n.getAdminPage()
}

func (n *number) Deactivate() {
	if n.cancel != nil {
		n.cancel()
	}
}

func (n *number) numberGetChart() template.HTML {
	n.AnswerLock.Lock()
	defer n.AnswerLock.Unlock()

	keys := make([]int, 0, len(n.NumberAnswers))
	for k := range n.NumberAnswers {
		keys = append(keys, k)
	}

	sort.Sort(sort.IntSlice(keys))

	v := make([]helper.ChartValue, len(keys))
	correct := make([]bool, len(keys))

	for i := range keys {
		v[i].Label = strconv.Itoa(keys[i])
		v[i].Value = float64(n.NumberAnswers[keys[i]])
		correct[i] = n.isCorrect(strconv.Itoa(keys[i]))
	}
	return helper.BarChart(v, "numberChart", n.Question, correct)
}

func (n *number) getAdminPage() template.HTML {
	n.AnswerLock.Lock()
	defer n.AnswerLock.Unlock()

	keys := make([]int, 0, len(n.NumberAnswers))
	for k := range n.NumberAnswers {
		keys = append(keys, k)
	}

	sort.Sort(sort.IntSlice(keys))

	td := numberAdminStruct{
		Question: n.Question,
		Answers: make([]struct {
			Question int
			Count    int
			Correct  bool
		}, 0, len(n.NumberAnswers)),
		HasCorrect:   n.HasCorrect,
		CorrectCount: n.CorrectCount,
		Submitted:    n.NumberSubmitted,
		Translation:  translation.GetDefaultTranslation(),
	}
	for i := range keys {
		td.Answers = append(td.Answers, struct {
			Question int
			Count    int
			Correct  bool
		}{keys[i], n.NumberAnswers[keys[i]], n.isCorrect(strconv.Itoa(keys[i]))})
	}

	var buf bytes.Buffer
	err := numberAdminTemplate.Execute(&buf, td)
	if err != nil {
		log.Printf("error executing numberAdmin: %s", err.Error())
	}
	return template.HTML(buf.Bytes())
}

func (n *number) isCorrect(s string) bool {
	if !n.HasCorrect {
		return false
	}
	a, errA := strconv.ParseFloat(s, 64)
	b, errB := strconv.ParseFloat(n.CorrectValue, 64)
	if errA == nil && errB == nil {
		return a == b
	}
	return s == n.CorrectValue
}

type numberResultStruct struct {
	Answers      map[int]int
	HasCorrect   bool
	CorrectValue string
	CorrectCount int
}

func (n *number) GetAdminDownload() []byte {
	n.AnswerLock.Lock()
	defer n.AnswerLock.Unlock()

	b, err := json.Marshal(numberResultStruct{Answers: n.NumberAnswers, HasCorrect: n.HasCorrect, CorrectValue: n.CorrectValue, CorrectCount: n.CorrectCount})
	if err != nil {
		return []byte(err.Error())
	}
	return b
}
