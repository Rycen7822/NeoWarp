package swarm

import (
	"slices"
	"sort"
	"strings"
)

func isMentionPreChar(c byte) bool {
	return (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') ||
		c == '_' || c == '.' || c == '/' || c == '-'
}

func isMentionStartChar(c byte) bool {
	return (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9')
}

func isMentionBodyChar(c byte) bool {
	return isMentionStartChar(c) || c == '_' || c == '-'
}

// ParseMentions extracts ordered unique @member recipients and @all presence
// constrained to registered swarm members so code symbols are not misclassified.
func ParseMentions(text string, knownMembers map[string]bool) ([]string, bool) {
	if text == "" || strings.IndexByte(text, '@') < 0 {
		return nil, false
	}
	var out []string
	var lowerBuf [24]byte
	hasAll := false
	n := len(text)
	for pos := 0; pos < n; {
		idx := strings.IndexByte(text[pos:], '@')
		if idx < 0 {
			break
		}
		at := pos + idx
		if at > 0 && isMentionPreChar(text[at-1]) {
			pos = at + 1
			continue
		}
		tokStart := at + 1
		if tokStart >= n || !isMentionStartChar(text[tokStart]) {
			pos = tokStart
			continue
		}
		tokEnd := tokStart + 1
		maxEnd := min(n, tokStart+24)
		for tokEnd < maxEnd && isMentionBodyChar(text[tokEnd]) {
			tokEnd++
		}
		pos = tokEnd

		tokLen := tokEnd - tokStart
		hasUpper := false
		for i := 0; i < tokLen; i++ {
			c := text[tokStart+i]
			if c >= 'A' && c <= 'Z' {
				hasUpper = true
				lowerBuf[i] = c + ('a' - 'A')
			} else {
				lowerBuf[i] = c
			}
		}
		if tokLen == 3 && lowerBuf[0] == 'a' && lowerBuf[1] == 'l' && lowerBuf[2] == 'l' {
			hasAll = true
			continue
		}
		if len(knownMembers) > 0 {
			if hasUpper {
				if !knownMembers[string(lowerBuf[:tokLen])] {
					continue
				}
			} else if !knownMembers[text[tokStart:tokEnd]] {
				continue
			}
		}
		var tok string
		if hasUpper {
			tok = string(lowerBuf[:tokLen])
		} else {
			tok = text[tokStart:tokEnd]
		}
		if !slices.Contains(out, tok) {
			out = append(out, tok)
		}
	}
	return out, hasAll
}

// BuildHiveGraph projects a Swarm snapshot into hexagonal cells (center
// Coordinator + surrounding Thread cells) at timeline cursor maxSeq.
func BuildHiveGraph(snap Snapshot, maxSeq int) HiveGraph {
	totalSeq := snap.TotalPosts
	if maxSeq <= 0 || maxSeq > totalSeq {
		maxSeq = totalSeq
	}
	isLiveHead := maxSeq >= totalSeq

	seenAtSeq := make(map[string]bool)
	doneAtSeq := make(map[string]bool)
	var lastPost Post
	var recentPosts []Post
	for _, p := range snap.Posts {
		if p.Seq > maxSeq {
			break
		}
		lastPost = p
		recentPosts = append(recentPosts, p)
		seenAtSeq[p.Agent] = true
		for _, r := range p.Recipients {
			seenAtSeq[r] = true
		}
		low := strings.ToLower(p.Text)
		if strings.Contains(low, "[landed]") || strings.Contains(low, "[done]") {
			doneAtSeq[p.Agent] = true
		}
	}

	memberByName := make(map[string]Member, len(snap.Members))
	for _, m := range snap.Members {
		memberByName[m.Name] = m
	}

	memberCell := map[string]string{"coordinator": "coordinator"}
	const maxVisibleDots = 5
	var threadCells []HiveCell
	totalDone, totalTasks := 0, 0
	for _, th := range snap.Threads {
		cell := HiveCell{
			ID:      th.ID,
			Title:   th.Title,
			IsOther: th.IsOther,
		}
		cellDone, cellTotal := 0, 0
		for _, t := range th.Tasks {
			if !isLiveHead && len(seenAtSeq) > 0 && !seenAtSeq[t.Member] {
				continue
			}
			cellTotal++
			memberCell[t.Member] = th.ID
			grp := GroupActive
			if m, ok := memberByName[t.Member]; ok {
				grp = m.Group
			} else if t.Status == "done" {
				grp = GroupRetired
			}
			taskDone := t.Status == "done"
			if !isLiveHead {
				taskDone = doneAtSeq[t.Member]
				if taskDone {
					grp = GroupRetired
				} else if grp == GroupRetired {
					grp = GroupActive
				}
			}
			if taskDone {
				cellDone++
			}
			justAct := lastPost.Seq > 0 && strings.EqualFold(lastPost.Agent, t.Member)
			if justAct {
				cell.JustSent = true
			}
			if len(cell.Members) < maxVisibleDots {
				cell.Members = append(cell.Members, HiveMemberDot{
					Name:    t.Member,
					Group:   grp,
					JustAct: justAct,
				})
			} else {
				cell.OverflowCount++
			}
		}
		if cellTotal == 0 {
			continue
		}
		if isLiveHead {
			cell.Done = th.Done
			cell.Total = th.Total
		} else {
			cell.Done = cellDone
			cell.Total = cellTotal
		}
		if cell.Total > 0 {
			cell.Progress = float32(cell.Done) / float32(cell.Total)
		}
		totalDone += cell.Done
		totalTasks += cell.Total
		threadCells = append(threadCells, cell)
	}

	coordDone, coordTotal := totalDone, totalTasks
	if isLiveHead && snap.TasksTotal > 0 {
		coordDone = snap.TasksDone
		coordTotal = snap.TasksTotal
	}
	var coordProgress float32
	if coordTotal > 0 {
		coordProgress = float32(coordDone) / float32(coordTotal)
	}
	cells := make([]HiveCell, 0, 1+len(threadCells))
	cells = append(cells, HiveCell{
		ID:            "coordinator",
		Title:         "Coordinator",
		IsCoordinator: true,
		Done:          coordDone,
		Total:         coordTotal,
		Progress:      coordProgress,
		JustSent:      lastPost.Seq > 0 && strings.EqualFold(lastPost.Agent, "coordinator"),
	})
	cells = append(cells, threadCells...)

	var messageEdges []HiveMessageEdge
	if lastPost.Seq > 0 {
		seenMsg := make(map[string]bool)
		addMsgEdge := func(p Post) {
			fc := memberCell[p.Agent]
			if fc == "" {
				return
			}
			for _, target := range p.Recipients {
				tc := memberCell[target]
				if tc == "" || fc == tc {
					continue
				}
				key := p.Agent + "->" + target
				if seenMsg[key] {
					continue
				}
				seenMsg[key] = true
				messageEdges = append(messageEdges, HiveMessageEdge{
					FromCellID: fc,
					ToCellID:   tc,
					FromMember: p.Agent,
					ToMember:   target,
				})
			}
		}
		addMsgEdge(lastPost)
		for i := len(recentPosts) - 2; i >= 0 && len(messageEdges) < 4; i-- {
			prev := recentPosts[i]
			if prev.Agent != lastPost.Agent {
				break
			}
			if lastPost.UnixSec > 0 && prev.UnixSec > 0 && lastPost.UnixSec-prev.UnixSec > 10 {
				break
			}
			addMsgEdge(prev)
		}
	}

	var waitEdges []HiveWaitEdge
	seenWait := make(map[string]bool)
	for _, m := range snap.Members {
		if !m.InReview {
			continue
		}
		fc := memberCell[m.Name]
		if fc == "" {
			continue
		}
		for i := len(recentPosts) - 1; i >= 0; i-- {
			p := recentPosts[i]
			if p.Agent != m.Name || len(p.Recipients) == 0 {
				continue
			}
			target := p.Recipients[0]
			tc := memberCell[target]
			if tc != "" && tc != fc {
				key := fc + "->" + tc
				if !seenWait[key] {
					seenWait[key] = true
					waitEdges = append(waitEdges, HiveWaitEdge{
						FromCellID: fc,
						ToCellID:   tc,
						FromMember: m.Name,
						ToMember:   target,
					})
				}
			}
			break
		}
	}

	return HiveGraph{
		Seq:          maxSeq,
		TotalSeq:     totalSeq,
		Cells:        cells,
		MessageEdges: messageEdges,
		WaitEdges:    waitEdges,
	}
}

// BuildMentionsGraph builds the weighted @mention directed graph up to opts.MaxSeq.
func BuildMentionsGraph(snap Snapshot, opts GraphOptions) MentionsGraph {
	totalSeq := snap.TotalPosts
	maxSeq := opts.MaxSeq
	if maxSeq <= 0 || maxSeq > totalSeq {
		maxSeq = totalSeq
	}

	visible := make(map[string]Member, len(snap.Members))
	for _, m := range snap.Members {
		if m.Internal && m.LastPostSeq == 0 {
			continue
		}
		if opts.HideInactive && m.Group == GroupRetired {
			continue
		}
		visible[m.Name] = m
	}

	postCount := make(map[string]int, len(visible))
	noMention := make(map[string]bool)
	directCounts := make(map[string]int)
	allCounts := make(map[string]int)
	allPosts := 0
	var lastPost Post

	for _, p := range snap.Posts {
		if p.Seq > maxSeq {
			continue
		}
		lastPost = p
		postCount[p.Agent]++
		if p.HasNoMention {
			noMention[p.Agent] = true
		}
		if p.HasAllMention {
			allPosts++
			if opts.ExpandAll {
				for target := range visible {
					if target == p.Agent {
						continue
					}
					allCounts[p.Agent+"\x00"+target]++
				}
			}
		}
		for _, r := range p.Recipients {
			if r == p.Agent {
				continue
			}
			if _, okFrom := visible[p.Agent]; !okFrom {
				continue
			}
			if _, okTo := visible[r]; !okTo {
				continue
			}
			directCounts[p.Agent+"\x00"+r]++
		}
	}

	nodes := make([]MentionNode, 0, len(visible))
	for _, m := range snap.Members {
		if _, ok := visible[m.Name]; !ok {
			continue
		}
		nodes = append(nodes, MentionNode{
			Name:          m.Name,
			Group:         m.Group,
			IsCoordinator: m.Group == GroupCoordinator,
			NoMentionPost: noMention[m.Name],
			JustSent:      lastPost.Seq > 0 && strings.EqualFold(lastPost.Agent, m.Name),
			PostCount:     postCount[m.Name],
		})
	}

	var edges []MentionEdge
	addEdges := func(counts map[string]int, viaAll bool) {
		keys := make([]string, 0, len(counts))
		for k := range counts {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			parts := strings.SplitN(k, "\x00", 2)
			if len(parts) != 2 {
				continue
			}
			from, to := parts[0], parts[1]
			oppKey := to + "\x00" + from
			hasOpp := directCounts[oppKey] > 0 || allCounts[oppKey] > 0
			justSent := false
			if lastPost.Seq > 0 && strings.EqualFold(lastPost.Agent, from) {
				if viaAll && lastPost.HasAllMention {
					justSent = true
				} else {
					for _, r := range lastPost.Recipients {
						if strings.EqualFold(r, to) {
							justSent = true
							break
						}
					}
				}
			}
			edges = append(edges, MentionEdge{
				From:      from,
				To:        to,
				Count:     counts[k],
				ViaAll:    viaAll,
				JustSent:  justSent,
				HasOppDir: hasOpp,
			})
		}
	}
	addEdges(directCounts, false)
	if opts.ExpandAll {
		addEdges(allCounts, true)
	}

	return MentionsGraph{
		Seq:             maxSeq,
		TotalSeq:        totalSeq,
		Nodes:           nodes,
		Edges:           edges,
		AllMentionPosts: allPosts,
	}
}
