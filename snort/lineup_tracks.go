package snort

import (
	"regexp"
	"sort"
	"strings"
)

// Tracks: one lowercase word each, 3 to 6 talks in a track, keynotes in
// none (Marek's rule). Snort proposes them from what the talks say, by a
// fixed list of themes; every track can be changed on the page.

const (
	trackMin = 3
	trackMax = 6
)

// themes: a track's name and the word starts that speak for it.
var themes = []struct{ name, words string }{
	{"agents", "agent agentic mcp copilot autonomous assistant"},
	{"ai", "ai llm genai rag prompt inference gpt model generative"},
	{"mlops", "mlops ml training feature-store notebook gpu"},
	{"security", "security secure vulnerab threat attack zero-trust secret iam devsecops exploit sbom supply"},
	{"compliance", "compliance audit regulat governance policy gdpr sovereign fedramp hipaa pci"},
	{"observability", "observab monitoring telemetry opentelemetry otel tracing metric logs prometheus grafana ebpf"},
	{"reliability", "reliab resilien slo sla chaos failover disaster recovery availability uptime"},
	{"incidents", "incident outage postmortem on-call oncall pager root-cause mttr alert"},
	{"pipelines", "pipeline ci cd cicd deployment deploy release rollout gitops argo jenkins canary"},
	{"kubernetes", "kubernetes k8s container helm operator cluster istio mesh docker"},
	{"cloud", "cloud aws azure gcp serverless lambda multi-cloud hybrid"},
	{"infrastructure", "infrastructure terraform iac opentofu pulumi ansible provisioning configuration drift"},
	{"platforms", "platform idp backstage self-service golden portal developer-experience"},
	{"finops", "finops cost spend budget saving waste"},
	{"data", "data database sql postgres kafka streaming warehouse lakehouse etl analytics"},
	{"performance", "performance latency throughput scaling scale cache tuning optimiz load"},
	{"architecture", "architecture microservice event-driven api distributed design monolith integration"},
	{"testing", "test testing quality qa validation verification"},
	{"automation", "automat workflow orchestrat scripting toil"},
	{"migration", "migrat moderniz legacy refactor mainframe"},
	{"culture", "culture team leadership people collaboration career organization human"},
	{"industry", "bank financial healthcare retail telecom payment insurance manufacturing"},
}

var themeWord = regexp.MustCompile(`[a-z0-9]+(?:-[a-z0-9]+)*`)

// fits scores a talk against every theme: the title counts most.
func fits(t *lineupTalk) []float64 {
	out := make([]float64, len(themes))
	count := func(text string, weight, most float64) {
		words := themeWord.FindAllString(strings.ToLower(text), -1)
		for i, th := range themes {
			got := 0.0
			for _, stem := range strings.Fields(th.words) {
				for _, w := range words {
					if w == stem || w == stem+"s" || len(stem) >= 4 && strings.HasPrefix(w, stem) {
						got += weight
					}
				}
			}
			out[i] += min(got, most)
		}
	}
	count(t.title(), 5, 15)
	count(t.Abstract, 1, 6)
	return out
}

// proposeTracks sorts talks into tracks of 3 to 6. Fewer than three talks
// make one short track.
func proposeTracks(talks []*lineupTalk) []string {
	n := len(talks)
	if n == 0 {
		return nil
	}
	fit := make([][]float64, n)
	for i, t := range talks {
		fit[i] = fits(t)
	}
	k := min(max((2*n+8)/9, (n+trackMax-1)/trackMax, 1), max(n/trackMin, 1), len(themes))
	// The k themes that together suit the talks best, one by one.
	best := make([]float64, n)
	var use []int
	for len(use) < k {
		pick, gain := -1, -1.0
		for th := range themes {
			if containsInt(use, th) {
				continue
			}
			var gains []float64
			for i := range talks {
				gains = append(gains, max(0, fit[i][th]-best[i]))
			}
			sort.Sort(sort.Reverse(sort.Float64Slice(gains)))
			g := 0.0
			for _, x := range gains[:min(trackMax, n)] { // more than a track holds counts for nothing
				g += x
			}
			if g > gain {
				pick, gain = th, g
			}
		}
		use = append(use, pick)
		for i := range talks {
			best[i] = max(best[i], fit[i][pick])
		}
	}
	// Each talk to its best track with room, the clearest cases first.
	order := make([]int, n)
	for i := range order {
		order[i] = i
	}
	margin := func(i int) float64 {
		a, b := -1.0, -1.0
		for _, th := range use {
			if f := fit[i][th]; f > a {
				a, b = f, a
			} else if f > b {
				b = f
			}
		}
		return a - b
	}
	sort.SliceStable(order, func(a, b int) bool { return margin(order[a]) > margin(order[b]) })
	in, size := make([]int, n), make([]int, k)
	for _, i := range order {
		to := -1
		for j, th := range use {
			if size[j] < trackMax && (to < 0 || fit[i][th] > fit[i][use[to]]) {
				to = j
			}
		}
		in[i] = to
		size[to]++
	}
	// A track under three takes the talk that loses the least by moving.
	for moved := true; moved; {
		moved = false
		for j := range use {
			if size[j] >= trackMin {
				continue
			}
			who, loss := -1, 0.0
			for i := range talks {
				if in[i] == j || size[in[i]] <= trackMin {
					continue
				}
				if l := fit[i][use[in[i]]] - fit[i][use[j]]; who < 0 || l < loss {
					who, loss = i, l
				}
			}
			if who >= 0 {
				size[in[who]]--
				in[who] = j
				size[j]++
				moved = true
			}
		}
	}
	out := make([]string, n)
	for i := range talks {
		out[i] = themes[use[in[i]]].name
	}
	return out
}

func containsInt(list []int, x int) bool {
	for _, v := range list {
		if v == x {
			return true
		}
	}
	return false
}
