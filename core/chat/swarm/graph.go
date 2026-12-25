package swarm

import (
	"sort"
	"strings"
)

// ParseMentions extracts ordered unique @member recipients and @all presence
// constrained to registered swarm members so code symbols are not misclassified.
func ParseMentions(text string, knownMembers map[string]bool) ([]string, bool) {
	if text == "" {
		return nil, false
	}
	matches := reMentionToken.FindAllStringSubmatch(text, -1)
	if len(matches) == 0 {
		return nil, false
	}
	seen := make(map[string]bool, len(matches))
	var out []string
	hasAll := false
	for _, m := range matches {
		if len(m) < 2 {
			continue
		}
		tok := strings.ToLower(strings.TrimSpace(m[1]))
		if tok == "" {
			continue
		}
		if tok == "all" {
			hasAll = true
			continue
		}
		if len(knownMembers) > 0 && !knownMembers[tok] {
			continue
		}
		if !seen[tok] {
			seen[tok] = true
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
	var lastPost Post
	for _, p := range snap.Posts {
		if p.Seq <= maxSeq {
			lastPost = p
		}
	}

	memberByName := make(map[string]Member, len(snap.Members))
	for _, m := range snap.Members {
		memberByName[m.Name] = m
	}

	memberCell := map[string]string{"coordinator": "coordinator"}
	var coordProgress float32
	if snap.TasksTotal > 0 {
		coordProgress = float32(snap.TasksDone) / float32(snap.TasksTotal)
	}
	cells := []HiveCell{{
		ID:            "coordinator",
		Title:         "Coordinator",
		IsCoordinator: true,
		Done:          snap.TasksDone,
		Total:         snap.TasksTotal,
		Progress:      coordProgress,
		JustSent:      lastPost.Seq > 0 && strings.EqualFold(lastPost.Agent, "coordinator"),
	}}

	const maxVisibleDots = 5
	for _, th := range snap.Threads {
		var prog float32
		if th.Total > 0 {
			prog = float32(th.Done) / float32(th.Total)
		}
		cell := HiveCell{
			ID:       th.ID,
			Title:    th.Title,
			IsOther:  th.IsOther,
			Done:     th.Done,
			Total:    th.Total,
			Progress: prog,
		}
		for _, t := range th.Tasks {
			memberCell[t.Member] = th.ID
			grp := GroupActive
			if m, ok := memberByName[t.Member]; ok {
				grp = m.Group
			} else if t.Status == "done" {
				grp = GroupRetired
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
		cells = append(cells, cell)
	}

	var waitEdges []HiveWaitEdge
	if lastPost.Seq > 0 {
		fromCell := memberCell[lastPost.Agent]
		seenPair := make(map[string]bool)
		for _, target := range lastPost.Recipients {
			toCell := memberCell[target]
			if fromCell == "" || toCell == "" || fromCell == toCell {
				continue
			}
			key := fromCell + "->" + toCell
			if seenPair[key] {
				continue
			}
			seenPair[key] = true
			waitEdges = append(waitEdges, HiveWaitEdge{
				FromCellID: fromCell,
				ToCellID:   toCell,
				FromMember: lastPost.Agent,
				ToMember:   target,
			})
		}
	}

	return HiveGraph{
		Seq:       maxSeq,
		TotalSeq:  totalSeq,
		Cells:     cells,
		WaitEdges: waitEdges,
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
