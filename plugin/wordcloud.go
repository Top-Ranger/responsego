// SPDX-License-Identifier: Apache-2.0
// Copyright 2023,2025 Marcus Soll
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
	"math"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/Top-Ranger/responsego/registry"
	"github.com/Top-Ranger/responsego/translation"
)

func init() {
	err := registry.RegisterFeedbackPlugin(func() registry.FeedbackPlugin { return new(wordcloud) }, "Wordcloud")
	if err != nil {
		panic(err)
	}
}

const wordcloudConfig = `
<h1>%s</h1>
<p><label for="wc_textarea">%s:</label> <input class="fullwidth" type="text" id="wc_textarea" autocomplete="off"></p>
<p><button onclick="sendActivate('Wordcloud', document.getElementById('wc_textarea').value)">%s</button></p>
<p><button onclick="saveElement('Wordcloud', document.getElementById('wc_textarea').value, '%s: '+document.getElementById('wc_textarea').value.substring(0,80)+(document.getElementById('wc_textarea').value.length>80?'[...]':''))">%s</button></p>`

var wordcloudHTML = template.Must(template.New("wordcloud").Parse(`
<h1 id="wc_bug">BUG</h1>
<div class="wc-wrap">
	<canvas id="ctx"></canvas>
</div>
<input class="fullwidth" type="text" id="InputData" rows="4" autocomplete="off" maxlength="25">
<p><button onclick="sendData('Wordcloud', document.getElementById('InputData').value); document.getElementById('InputData').value = ''">{{.Translation.Submit}}</button></p>
<script>
var wcCanvas = document.getElementById('ctx');
var wcUpdate = -1;
var wcLastData = null;
var wcPalette = ['#179e9e', '#FF1212', '#2b6cb0', '#b7791f', '#6b46c1', '#2c7a7b', '#c53030', '#1a1a1a'];

function wcColor(word) {
  var h = 0;
  for(var i = 0; i < word.length; i++) {
    h = (h * 31 + word.charCodeAt(i)) & 0x7fffffff;
  }
  return wcPalette[h % wcPalette.length];
}

data_function = function(b) {
   try {
	var data = JSON.parse(b);
	if(wcUpdate != data.Update){
	  wcUpdate = data.Update;
	  wcLastData = data;
	  wcRender();
	}
   } catch (e) {
    console.log(e);
   }
};

window.addEventListener('resize', function() {
  if(wcLastData !== null) {
    wcRender();
  }
});

function wcRender() {
  var wrap = wcCanvas.parentElement;
  wcCanvas.width = wrap.clientWidth;
  wcCanvas.height = wrap.clientHeight;
  var list = [];
  var max = 0;
  for(var i = 0; i < wcLastData.Labels.length; i++) {
    if(wcLastData.Labels[i] === '') {
      continue;
    }
    list.push([wcLastData.Labels[i], wcLastData.Data[i]]);
    if(wcLastData.Data[i] > max) {
      max = wcLastData.Data[i];
    }
  }
  if(list.length === 0 || max <= 0) {
    wcCanvas.getContext('2d').clearRect(0, 0, wcCanvas.width, wcCanvas.height);
    return;
  }
  var maxFont = Math.max(30, Math.min(wcCanvas.width, wcCanvas.height) / 6);
  WordCloud(wcCanvas, {
    list: list,
    fontFamily: 'Oxygen, sans-serif',
    weightFactor: function(weight) { return Math.max(1, maxFont * Math.sqrt(weight / max)); },
    minSize: 9,
    color: function(word) { return wcColor(word); },
    backgroundColor: 'rgba(0, 0, 0, 0)',
    wait: list.length <= 150 ? 25 : 0,
    rotateRatio: 0.5,
    rotationSteps: 2,
    gridSize: 8,
    drawOutOfBound: false,
    shrinkToFit: true
  });
};

document.getElementById("wc_bug").classList.add("hidden")

document.getElementById("InputData").addEventListener("keydown", function(event) {
  if(event.key === "Enter") {
    event.preventDefault();
    sendData('Wordcloud', document.getElementById('InputData').value);
    document.getElementById('InputData').value = '';
  }
});
</script>
`))

type wordcloudHTMLStruct struct {
	Title       string
	Translation translation.Translation
}

type wordcloud struct {
	adminHTML  chan<- template.HTML
	userHTML   chan<- template.HTML
	adminInput <-chan []byte
	userInput  <-chan []byte
	ctx        context.Context
	cancel     context.CancelFunc
	adminData  chan<- []byte
	userData   chan<- []byte

	update       int
	wordcloudMap map[string]int
	totalBytes   int
	cacheHTML    template.HTML
	l            sync.Mutex
	htmlCache    template.HTML
}

type wordcloudUpdate struct {
	Labels []string
	Data   []int
	Update int
}

const (
	maxWordcloudWords = 100000
	maxWordcloudBytes = 64 << 20
)

func (w *wordcloud) ConfigHTML() (string, template.HTML) {
	tl := translation.GetDefaultTranslation()
	return tl.DisplayWordcloud, template.HTML(fmt.Sprintf(wordcloudConfig, template.HTMLEscapeString(tl.DisplayWordcloud), template.HTMLEscapeString(tl.Title), template.HTMLEscapeString(tl.Activate), template.HTMLEscapeString(tl.DisplayWordcloud), template.HTMLEscapeString(tl.SaveElement)))
}

func (w *wordcloud) AdminHTMLChannel(c chan<- template.HTML) {
	w.adminHTML = c
}

func (w *wordcloud) UserHTMLChannel(c chan<- template.HTML) {
	w.userHTML = c
}

func (w *wordcloud) AdminDataChannel(c chan<- []byte) {
	w.adminData = c
}

func (w *wordcloud) UserDataChannel(c chan<- []byte) {
	w.userData = c
}

func (w *wordcloud) ReceiveUserChannel(c <-chan []byte) {
	w.userInput = c
}

func (w *wordcloud) ReceiveAdminChannel(c <-chan []byte) {
	w.adminInput = c
}

func (w *wordcloud) AllowMultipleSubmissions() bool { return true }

func (w *wordcloud) Activate(by []byte) error {
	w.l.Lock()
	defer w.l.Unlock()
	w.ctx = context.Background()
	w.ctx, w.cancel = context.WithCancel(w.ctx)
	w.wordcloudMap = make(map[string]int)
	w.totalBytes = 0

	go w.wordcloudWorker(w.ctx)
	var buf bytes.Buffer
	err := wordcloudHTML.Execute(&buf, wordcloudHTMLStruct{Title: string(by), Translation: translation.GetDefaultTranslation()})
	if err != nil {
		log.Printf("error executing wordcloud: %s", err.Error())
	}

	b := template.HTML(buf.Bytes())
	w.htmlCache = b
	sendHTML(w.ctx, w.adminHTML, b)
	sendHTML(w.ctx, w.userHTML, b)

	return nil
}

func (w *wordcloud) GetLastHTMLUser() template.HTML {
	return w.htmlCache
}

func (w *wordcloud) GetLastHTMLAdmin() template.HTML {
	return w.htmlCache
}

func (w *wordcloud) Deactivate() {
	w.l.Lock()
	defer w.l.Unlock()
	if w.cancel != nil {
		w.cancel()
	}
}

func (w *wordcloud) wordcloudWorker(ctx context.Context) {
	done := w.ctx.Done()
	ticker := time.NewTicker(5 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case b := <-w.adminInput:
			w.l.Lock()
			word := string(b)
			word = strings.ToLower(word)
			word = strings.TrimSpace(word)
			if word != "" {
				w.addWord(word)
			}
			w.l.Unlock()
		case b := <-w.userInput:
			w.l.Lock()
			word := string(b)
			word = strings.ToLower(word)
			word = strings.TrimSpace(word)
			if word != "" {
				w.addWord(word)
			}
			w.l.Unlock()
		case <-ticker.C:
			w.l.Lock()
			wu := wordcloudUpdate{
				Labels: make([]string, 0, len(w.wordcloudMap)),
				Data:   make([]int, 0, len(w.wordcloudMap)),
				Update: w.update,
			}
			max := 0
			for k, v := range w.wordcloudMap {
				if v > max {
					max = v
				}
				wu.Labels = append(wu.Labels, k)
				wu.Data = append(wu.Data, v)
			}
			w.l.Unlock()
			if max <= 1 { // Needed due to log(1) = 0
				max = 2
			}
			factor := 36 / math.Log2(float64(max))
			for i := range wu.Data {
				if wu.Data[i] <= 1 { // Needed due to log(1) = 0
					wu.Data[i] = 2
				}
				wu.Data[i] = int(math.Log2(float64(wu.Data[i])) * factor)
				if wu.Data[i] == 0 {
					wu.Data[i] = 1
				}
			}
			sort.Sort(&wu)
			j, err := json.Marshal(wu)
			if err != nil {
				log.Printf("wordcloud: Error marshaling update: (%s)", err.Error())
				continue
			}
			sendData(w.ctx, w.adminData, j)
			sendData(w.ctx, w.userData, j)
		case <-done:
			return
		}
	}
}

func (w *wordcloud) addWord(word string) {
	_, exists := w.wordcloudMap[word]
	if !exists && (len(w.wordcloudMap) >= maxWordcloudWords || w.totalBytes+len(word) > maxWordcloudBytes) {
		return
	}
	if !exists {
		w.totalBytes += len(word)
	}
	i, _ := w.wordcloudMap[word]
	w.wordcloudMap[word] = i + 1
	w.update++
}

func (w *wordcloud) GetAdminDownload() []byte {
	w.l.Lock()
	defer w.l.Unlock()

	b, err := json.Marshal(w.wordcloudMap)
	if err != nil {
		return []byte(err.Error())
	}
	return b
}

// Needed for sort.Sort

func (wcu *wordcloudUpdate) Len() int {
	return len(wcu.Labels)
}
func (wcu *wordcloudUpdate) Less(i, j int) bool {
	return wcu.Data[i] > wcu.Data[j] // More score = earlier
}
func (wcu *wordcloudUpdate) Swap(i, j int) {
	wcu.Data[i], wcu.Data[j], wcu.Labels[i], wcu.Labels[j] = wcu.Data[j], wcu.Data[i], wcu.Labels[j], wcu.Labels[i]
}
