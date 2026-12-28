package mathview

import (
	"strings"
	"sync"
)

type AtomClass uint8

const (
	AtomOrd AtomClass = iota
	AtomOp
	AtomBin
	AtomRel
	AtomOpen
	AtomClose
	AtomPunct
	AtomInner
)

type MathStyle uint8

const (
	StyleDefault MathStyle = iota
	StyleRoman
	StyleItalic
	StyleBold
	StyleBlackboard
	StyleCalligraphic
	StyleFraktur
	StyleSans
	StyleMono
	StyleText
	StyleOperator
)

type SymbolInfo struct {
	Glyph string
	Class AtomClass
	Greek bool
	Upper bool
}

type BigOpInfo struct {
	Glyph         string
	Named         bool
	DefaultLimits bool
	Integral      bool
}

type AccentKind uint8

const (
	AccentNone AccentKind = iota
	AccentHat
	AccentWideHat
	AccentTilde
	AccentWideTilde
	AccentVec
	AccentBar
	AccentOverline
	AccentUnderline
	AccentDot
	AccentDDot
	AccentDDDot
	AccentCheck
	AccentBreve
	AccentAcute
	AccentGrave
	AccentRing
	AccentOverbrace
	AccentUnderbrace
	AccentOverRightArrow
	AccentOverLeftArrow
	AccentOverBothArrow
	AccentBoxed
	AccentCancel
)

type DelimKind uint8

const (
	DelimNone DelimKind = iota
	DelimEmpty
	DelimLParen
	DelimRParen
	DelimLBracket
	DelimRBracket
	DelimLBrace
	DelimRBrace
	DelimPipe
	DelimDoublePipe
	DelimLAngle
	DelimRAngle
	DelimLFloor
	DelimRFloor
	DelimLCeil
	DelimRCeil
	DelimSlash
	DelimBackslash
)

var (
	symbolTablesOnce   sync.Once
	symbolTable        map[string]SymbolInfo
	bigOpTable         map[string]BigOpInfo
	accentTable        map[string]AccentKind
	spacingTable       map[string]float32
	styleCommandTable  map[string]MathStyle
	negatedSymbolTable map[string]string
)

func ensureSymbolTables() {
	symbolTablesOnce.Do(initSymbolTables)
}

func initSymbolTables() {
	symbolTable = map[string]SymbolInfo{
		"alpha":      {Glyph: "α", Class: AtomOrd, Greek: true},
		"beta":       {Glyph: "β", Class: AtomOrd, Greek: true},
		"gamma":      {Glyph: "γ", Class: AtomOrd, Greek: true},
		"delta":      {Glyph: "δ", Class: AtomOrd, Greek: true},
		"epsilon":    {Glyph: "ϵ", Class: AtomOrd, Greek: true},
		"varepsilon": {Glyph: "ε", Class: AtomOrd, Greek: true},
		"zeta":       {Glyph: "ζ", Class: AtomOrd, Greek: true},
		"eta":        {Glyph: "η", Class: AtomOrd, Greek: true},
		"theta":      {Glyph: "θ", Class: AtomOrd, Greek: true},
		"vartheta":   {Glyph: "ϑ", Class: AtomOrd, Greek: true},
		"iota":       {Glyph: "ι", Class: AtomOrd, Greek: true},
		"kappa":      {Glyph: "κ", Class: AtomOrd, Greek: true},
		"varkappa":   {Glyph: "ϰ", Class: AtomOrd, Greek: true},
		"lambda":     {Glyph: "λ", Class: AtomOrd, Greek: true},
		"mu":         {Glyph: "μ", Class: AtomOrd, Greek: true},
		"nu":         {Glyph: "ν", Class: AtomOrd, Greek: true},
		"xi":         {Glyph: "ξ", Class: AtomOrd, Greek: true},
		"omicron":    {Glyph: "ο", Class: AtomOrd, Greek: true},
		"pi":         {Glyph: "π", Class: AtomOrd, Greek: true},
		"varpi":      {Glyph: "ϖ", Class: AtomOrd, Greek: true},
		"rho":        {Glyph: "ρ", Class: AtomOrd, Greek: true},
		"varrho":     {Glyph: "ϱ", Class: AtomOrd, Greek: true},
		"sigma":      {Glyph: "σ", Class: AtomOrd, Greek: true},
		"varsigma":   {Glyph: "ς", Class: AtomOrd, Greek: true},
		"tau":        {Glyph: "τ", Class: AtomOrd, Greek: true},
		"upsilon":    {Glyph: "υ", Class: AtomOrd, Greek: true},
		"phi":        {Glyph: "ϕ", Class: AtomOrd, Greek: true},
		"varphi":     {Glyph: "φ", Class: AtomOrd, Greek: true},
		"chi":        {Glyph: "χ", Class: AtomOrd, Greek: true},
		"psi":        {Glyph: "ψ", Class: AtomOrd, Greek: true},
		"omega":      {Glyph: "ω", Class: AtomOrd, Greek: true},

		"Alpha":      {Glyph: "Α", Class: AtomOrd, Greek: true, Upper: true},
		"Beta":       {Glyph: "Β", Class: AtomOrd, Greek: true, Upper: true},
		"Gamma":      {Glyph: "Γ", Class: AtomOrd, Greek: true, Upper: true},
		"Delta":      {Glyph: "Δ", Class: AtomOrd, Greek: true, Upper: true},
		"Epsilon":    {Glyph: "Ε", Class: AtomOrd, Greek: true, Upper: true},
		"Zeta":       {Glyph: "Ζ", Class: AtomOrd, Greek: true, Upper: true},
		"Eta":        {Glyph: "Η", Class: AtomOrd, Greek: true, Upper: true},
		"Theta":      {Glyph: "Θ", Class: AtomOrd, Greek: true, Upper: true},
		"Iota":       {Glyph: "Ι", Class: AtomOrd, Greek: true, Upper: true},
		"Kappa":      {Glyph: "Κ", Class: AtomOrd, Greek: true, Upper: true},
		"Lambda":     {Glyph: "Λ", Class: AtomOrd, Greek: true, Upper: true},
		"Mu":         {Glyph: "Μ", Class: AtomOrd, Greek: true, Upper: true},
		"Nu":         {Glyph: "Ν", Class: AtomOrd, Greek: true, Upper: true},
		"Xi":         {Glyph: "Ξ", Class: AtomOrd, Greek: true, Upper: true},
		"Omicron":    {Glyph: "Ο", Class: AtomOrd, Greek: true, Upper: true},
		"Pi":         {Glyph: "Π", Class: AtomOrd, Greek: true, Upper: true},
		"Rho":        {Glyph: "Ρ", Class: AtomOrd, Greek: true, Upper: true},
		"Sigma":      {Glyph: "Σ", Class: AtomOrd, Greek: true, Upper: true},
		"Tau":        {Glyph: "Τ", Class: AtomOrd, Greek: true, Upper: true},
		"Upsilon":    {Glyph: "Υ", Class: AtomOrd, Greek: true, Upper: true},
		"Phi":        {Glyph: "Φ", Class: AtomOrd, Greek: true, Upper: true},
		"Chi":        {Glyph: "Χ", Class: AtomOrd, Greek: true, Upper: true},
		"Psi":        {Glyph: "Ψ", Class: AtomOrd, Greek: true, Upper: true},
		"Omega":      {Glyph: "Ω", Class: AtomOrd, Greek: true, Upper: true},
		"varGamma":   {Glyph: "𝛤", Class: AtomOrd, Greek: true, Upper: true},
		"varDelta":   {Glyph: "𝛥", Class: AtomOrd, Greek: true, Upper: true},
		"varTheta":   {Glyph: "𝛩", Class: AtomOrd, Greek: true, Upper: true},
		"varLambda":  {Glyph: "𝛬", Class: AtomOrd, Greek: true, Upper: true},
		"varXi":      {Glyph: "𝛯", Class: AtomOrd, Greek: true, Upper: true},
		"varPi":      {Glyph: "𝛱", Class: AtomOrd, Greek: true, Upper: true},
		"varSigma":   {Glyph: "𝛴", Class: AtomOrd, Greek: true, Upper: true},
		"varUpsilon": {Glyph: "𝛶", Class: AtomOrd, Greek: true, Upper: true},
		"varPhi":     {Glyph: "𝛷", Class: AtomOrd, Greek: true, Upper: true},
		"varPsi":     {Glyph: "𝛹", Class: AtomOrd, Greek: true, Upper: true},
		"varOmega":   {Glyph: "𝛺", Class: AtomOrd, Greek: true, Upper: true},

		"pm":              {Glyph: "±", Class: AtomBin},
		"mp":              {Glyph: "∓", Class: AtomBin},
		"times":           {Glyph: "×", Class: AtomBin},
		"div":             {Glyph: "÷", Class: AtomBin},
		"cdot":            {Glyph: "·", Class: AtomBin},
		"ast":             {Glyph: "∗", Class: AtomBin},
		"star":            {Glyph: "⋆", Class: AtomBin},
		"circ":            {Glyph: "∘", Class: AtomBin},
		"bullet":          {Glyph: "•", Class: AtomBin},
		"oplus":           {Glyph: "⊕", Class: AtomBin},
		"ominus":          {Glyph: "⊖", Class: AtomBin},
		"otimes":          {Glyph: "⊗", Class: AtomBin},
		"oslash":          {Glyph: "⊘", Class: AtomBin},
		"odot":            {Glyph: "⊙", Class: AtomBin},
		"dagger":          {Glyph: "†", Class: AtomBin},
		"ddagger":         {Glyph: "‡", Class: AtomBin},
		"setminus":        {Glyph: "∖", Class: AtomBin},
		"smallsetminus":   {Glyph: "∖", Class: AtomBin},
		"wr":              {Glyph: "≀", Class: AtomBin},
		"diamond":         {Glyph: "◇", Class: AtomBin},
		"triangleleft":    {Glyph: "◁", Class: AtomBin},
		"triangleright":   {Glyph: "▷", Class: AtomBin},
		"cup":             {Glyph: "∪", Class: AtomBin},
		"cap":             {Glyph: "∩", Class: AtomBin},
		"uplus":           {Glyph: "⊎", Class: AtomBin},
		"sqcap":           {Glyph: "⊓", Class: AtomBin},
		"sqcup":           {Glyph: "⊔", Class: AtomBin},
		"vee":             {Glyph: "∨", Class: AtomBin},
		"lor":             {Glyph: "∨", Class: AtomBin},
		"wedge":           {Glyph: "∧", Class: AtomBin},
		"land":            {Glyph: "∧", Class: AtomBin},
		"amalg":           {Glyph: "⨿", Class: AtomBin},
		"bigtriangleup":   {Glyph: "△", Class: AtomBin},
		"bigtriangledown": {Glyph: "▽", Class: AtomBin},
		"boxplus":         {Glyph: "⊞", Class: AtomBin},
		"boxminus":        {Glyph: "⊟", Class: AtomBin},
		"boxtimes":        {Glyph: "⊠", Class: AtomBin},
		"boxdot":          {Glyph: "⊡", Class: AtomBin},
		"ltimes":          {Glyph: "⋉", Class: AtomBin},
		"rtimes":          {Glyph: "⋊", Class: AtomBin},
		"bmod":            {Glyph: "mod", Class: AtomBin},

		"neq":        {Glyph: "≠", Class: AtomRel},
		"ne":         {Glyph: "≠", Class: AtomRel},
		"le":         {Glyph: "≤", Class: AtomRel},
		"leq":        {Glyph: "≤", Class: AtomRel},
		"leqslant":   {Glyph: "⩽", Class: AtomRel},
		"ge":         {Glyph: "≥", Class: AtomRel},
		"geq":        {Glyph: "≥", Class: AtomRel},
		"geqslant":   {Glyph: "⩾", Class: AtomRel},
		"ll":         {Glyph: "≪", Class: AtomRel},
		"gg":         {Glyph: "≫", Class: AtomRel},
		"lll":        {Glyph: "⋘", Class: AtomRel},
		"ggg":        {Glyph: "⋙", Class: AtomRel},
		"approx":     {Glyph: "≈", Class: AtomRel},
		"equiv":      {Glyph: "≡", Class: AtomRel},
		"sim":        {Glyph: "∼", Class: AtomRel},
		"simeq":      {Glyph: "≃", Class: AtomRel},
		"cong":       {Glyph: "≅", Class: AtomRel},
		"asymp":      {Glyph: "≍", Class: AtomRel},
		"propto":     {Glyph: "∝", Class: AtomRel},
		"doteq":      {Glyph: "≐", Class: AtomRel},
		"triangleq":  {Glyph: "≜", Class: AtomRel},
		"coloneqq":   {Glyph: "≔", Class: AtomRel},
		"eqqcolon":   {Glyph: "≕", Class: AtomRel},
		"prec":       {Glyph: "≺", Class: AtomRel},
		"preceq":     {Glyph: "⪯", Class: AtomRel},
		"succ":       {Glyph: "≻", Class: AtomRel},
		"succeq":     {Glyph: "⪰", Class: AtomRel},
		"in":         {Glyph: "∈", Class: AtomRel},
		"notin":      {Glyph: "∉", Class: AtomRel},
		"ni":         {Glyph: "∋", Class: AtomRel},
		"owns":       {Glyph: "∋", Class: AtomRel},
		"subset":     {Glyph: "⊂", Class: AtomRel},
		"subseteq":   {Glyph: "⊆", Class: AtomRel},
		"supset":     {Glyph: "⊃", Class: AtomRel},
		"supseteq":   {Glyph: "⊇", Class: AtomRel},
		"nsubseteq":  {Glyph: "⊈", Class: AtomRel},
		"nsupseteq":  {Glyph: "⊉", Class: AtomRel},
		"subsetneq":  {Glyph: "⊊", Class: AtomRel},
		"supsetneq":  {Glyph: "⊋", Class: AtomRel},
		"sqsubset":   {Glyph: "⊏", Class: AtomRel},
		"sqsubseteq": {Glyph: "⊑", Class: AtomRel},
		"sqsupset":   {Glyph: "⊐", Class: AtomRel},
		"sqsupseteq": {Glyph: "⊒", Class: AtomRel},
		"vdash":      {Glyph: "⊢", Class: AtomRel},
		"dashv":      {Glyph: "⊣", Class: AtomRel},
		"models":     {Glyph: "⊨", Class: AtomRel},
		"vDash":      {Glyph: "⊨", Class: AtomRel},
		"perp":       {Glyph: "⊥", Class: AtomRel},
		"parallel":   {Glyph: "∥", Class: AtomRel},
		"nparallel":  {Glyph: "∦", Class: AtomRel},
		"mid":        {Glyph: "∣", Class: AtomRel},
		"nmid":       {Glyph: "∤", Class: AtomRel},
		"bowtie":     {Glyph: "⋈", Class: AtomRel},
		"smile":      {Glyph: "⌣", Class: AtomRel},
		"frown":      {Glyph: "⌢", Class: AtomRel},

		"to":                 {Glyph: "→", Class: AtomRel},
		"rightarrow":         {Glyph: "→", Class: AtomRel},
		"gets":               {Glyph: "←", Class: AtomRel},
		"leftarrow":          {Glyph: "←", Class: AtomRel},
		"leftrightarrow":     {Glyph: "↔", Class: AtomRel},
		"Rightarrow":         {Glyph: "⇒", Class: AtomRel},
		"Leftarrow":          {Glyph: "⇐", Class: AtomRel},
		"Leftrightarrow":     {Glyph: "⇔", Class: AtomRel},
		"longrightarrow":     {Glyph: "⟶", Class: AtomRel},
		"longleftarrow":      {Glyph: "⟵", Class: AtomRel},
		"longleftrightarrow": {Glyph: "⟷", Class: AtomRel},
		"Longrightarrow":     {Glyph: "⟹", Class: AtomRel},
		"Longleftarrow":      {Glyph: "⟸", Class: AtomRel},
		"Longleftrightarrow": {Glyph: "⟺", Class: AtomRel},
		"iff":                {Glyph: "⟺", Class: AtomRel},
		"implies":            {Glyph: "⟹", Class: AtomRel},
		"impliedby":          {Glyph: "⟸", Class: AtomRel},
		"mapsto":             {Glyph: "↦", Class: AtomRel},
		"longmapsto":         {Glyph: "⟼", Class: AtomRel},
		"hookrightarrow":     {Glyph: "↪", Class: AtomRel},
		"hookleftarrow":      {Glyph: "↩", Class: AtomRel},
		"rightharpoonup":     {Glyph: "⇀", Class: AtomRel},
		"rightharpoondown":   {Glyph: "⇁", Class: AtomRel},
		"leftharpoonup":      {Glyph: "↼", Class: AtomRel},
		"leftharpoondown":    {Glyph: "↽", Class: AtomRel},
		"rightleftharpoons":  {Glyph: "⇌", Class: AtomRel},
		"uparrow":            {Glyph: "↑", Class: AtomRel},
		"downarrow":          {Glyph: "↓", Class: AtomRel},
		"updownarrow":        {Glyph: "↕", Class: AtomRel},
		"Uparrow":            {Glyph: "⇑", Class: AtomRel},
		"Downarrow":          {Glyph: "⇓", Class: AtomRel},
		"Updownarrow":        {Glyph: "⇕", Class: AtomRel},
		"nearrow":            {Glyph: "↗", Class: AtomRel},
		"searrow":            {Glyph: "↘", Class: AtomRel},
		"swarrow":            {Glyph: "↙", Class: AtomRel},
		"nwarrow":            {Glyph: "↖", Class: AtomRel},
		"twoheadrightarrow":  {Glyph: "↠", Class: AtomRel},
		"twoheadleftarrow":   {Glyph: "↞", Class: AtomRel},
		"rightsquigarrow":    {Glyph: "⇝", Class: AtomRel},
		"leadsto":            {Glyph: "⇝", Class: AtomRel},
		"nrightarrow":        {Glyph: "↛", Class: AtomRel},
		"nleftarrow":         {Glyph: "↚", Class: AtomRel},
		"nRightarrow":        {Glyph: "⇏", Class: AtomRel},
		"nLeftarrow":         {Glyph: "⇍", Class: AtomRel},
		"nLeftrightarrow":    {Glyph: "⇎", Class: AtomRel},

		"forall":         {Glyph: "∀", Class: AtomOrd},
		"exists":         {Glyph: "∃", Class: AtomOrd},
		"nexists":        {Glyph: "∄", Class: AtomOrd},
		"neg":            {Glyph: "¬", Class: AtomOrd},
		"lnot":           {Glyph: "¬", Class: AtomOrd},
		"top":            {Glyph: "⊤", Class: AtomOrd},
		"bot":            {Glyph: "⊥", Class: AtomOrd},
		"emptyset":       {Glyph: "∅", Class: AtomOrd},
		"varnothing":     {Glyph: "∅", Class: AtomOrd},
		"infty":          {Glyph: "∞", Class: AtomOrd},
		"nabla":          {Glyph: "∇", Class: AtomOrd},
		"partial":        {Glyph: "∂", Class: AtomOrd},
		"hbar":           {Glyph: "ℏ", Class: AtomOrd},
		"hslash":         {Glyph: "ℏ", Class: AtomOrd},
		"ell":            {Glyph: "ℓ", Class: AtomOrd},
		"wp":             {Glyph: "℘", Class: AtomOrd},
		"Re":             {Glyph: "ℜ", Class: AtomOrd},
		"Im":             {Glyph: "ℑ", Class: AtomOrd},
		"aleph":          {Glyph: "ℵ", Class: AtomOrd},
		"beth":           {Glyph: "ℶ", Class: AtomOrd},
		"gimel":          {Glyph: "ℷ", Class: AtomOrd},
		"daleth":         {Glyph: "ℸ", Class: AtomOrd},
		"imath":          {Glyph: "ı", Class: AtomOrd},
		"jmath":          {Glyph: "ȷ", Class: AtomOrd},
		"angle":          {Glyph: "∠", Class: AtomOrd},
		"measuredangle":  {Glyph: "∡", Class: AtomOrd},
		"sphericalangle": {Glyph: "∢", Class: AtomOrd},
		"triangle":       {Glyph: "△", Class: AtomOrd},
		"square":         {Glyph: "□", Class: AtomOrd},
		"blacksquare":    {Glyph: "■", Class: AtomOrd},
		"lozenge":        {Glyph: "◊", Class: AtomOrd},
		"prime":          {Glyph: "′", Class: AtomOrd},
		"backprime":      {Glyph: "‵", Class: AtomOrd},
		"surd":           {Glyph: "√", Class: AtomOrd},
		"checkmark":      {Glyph: "✓", Class: AtomOrd},
		"degree":         {Glyph: "°", Class: AtomOrd},
		"clubsuit":       {Glyph: "♣", Class: AtomOrd},
		"diamondsuit":    {Glyph: "♢", Class: AtomOrd},
		"heartsuit":      {Glyph: "♡", Class: AtomOrd},
		"spadesuit":      {Glyph: "♠", Class: AtomOrd},
		"flat":           {Glyph: "♭", Class: AtomOrd},
		"natural":        {Glyph: "♮", Class: AtomOrd},
		"sharp":          {Glyph: "♯", Class: AtomOrd},
		"therefore":      {Glyph: "∴", Class: AtomRel},
		"because":        {Glyph: "∵", Class: AtomRel},
		"complement":     {Glyph: "∁", Class: AtomOrd},
		"eth":            {Glyph: "ð", Class: AtomOrd},
		"mho":            {Glyph: "℧", Class: AtomOrd},

		"ldots":  {Glyph: "…", Class: AtomOrd},
		"dots":   {Glyph: "…", Class: AtomOrd},
		"dotsc":  {Glyph: "…", Class: AtomOrd},
		"dotsb":  {Glyph: "⋯", Class: AtomOrd},
		"dotsm":  {Glyph: "⋯", Class: AtomOrd},
		"dotsi":  {Glyph: "⋯", Class: AtomOrd},
		"dotso":  {Glyph: "…", Class: AtomOrd},
		"cdots":  {Glyph: "⋯", Class: AtomOrd},
		"vdots":  {Glyph: "⋮", Class: AtomOrd},
		"ddots":  {Glyph: "⋱", Class: AtomOrd},
		"iddots": {Glyph: "⋰", Class: AtomOrd},
		"colon":  {Glyph: ":", Class: AtomPunct},
		"ldotp":  {Glyph: ".", Class: AtomPunct},
		"cdotp":  {Glyph: "·", Class: AtomPunct},

		"{":             {Glyph: "{", Class: AtomOpen},
		"}":             {Glyph: "}", Class: AtomClose},
		"%":             {Glyph: "%", Class: AtomOrd},
		"$":             {Glyph: "$", Class: AtomOrd},
		"#":             {Glyph: "#", Class: AtomOrd},
		"&":             {Glyph: "&", Class: AtomOrd},
		"_":             {Glyph: "_", Class: AtomOrd},
		"lbrace":        {Glyph: "{", Class: AtomOpen},
		"rbrace":        {Glyph: "}", Class: AtomClose},
		"lbrack":        {Glyph: "[", Class: AtomOpen},
		"rbrack":        {Glyph: "]", Class: AtomClose},
		"langle":        {Glyph: "⟨", Class: AtomOpen},
		"rangle":        {Glyph: "⟩", Class: AtomClose},
		"lfloor":        {Glyph: "⌊", Class: AtomOpen},
		"rfloor":        {Glyph: "⌋", Class: AtomClose},
		"lceil":         {Glyph: "⌈", Class: AtomOpen},
		"rceil":         {Glyph: "⌉", Class: AtomClose},
		"vert":          {Glyph: "|", Class: AtomOrd},
		"lvert":         {Glyph: "|", Class: AtomOpen},
		"rvert":         {Glyph: "|", Class: AtomClose},
		"Vert":          {Glyph: "‖", Class: AtomOrd},
		"lVert":         {Glyph: "‖", Class: AtomOpen},
		"rVert":         {Glyph: "‖", Class: AtomClose},
		"|":             {Glyph: "‖", Class: AtomOrd},
		"backslash":     {Glyph: "\\", Class: AtomOrd},
		"textbackslash": {Glyph: "\\", Class: AtomOrd},
	}

	bigOpTable = map[string]BigOpInfo{
		"sum":       {Glyph: "∑", DefaultLimits: true},
		"prod":      {Glyph: "∏", DefaultLimits: true},
		"coprod":    {Glyph: "∐", DefaultLimits: true},
		"bigcup":    {Glyph: "⋃", DefaultLimits: true},
		"bigcap":    {Glyph: "⋂", DefaultLimits: true},
		"bigoplus":  {Glyph: "⨁", DefaultLimits: true},
		"bigotimes": {Glyph: "⨂", DefaultLimits: true},
		"bigodot":   {Glyph: "⨀", DefaultLimits: true},
		"bigsqcup":  {Glyph: "⨆", DefaultLimits: true},
		"biguplus":  {Glyph: "⨄", DefaultLimits: true},
		"bigvee":    {Glyph: "⋁", DefaultLimits: true},
		"bigwedge":  {Glyph: "⋀", DefaultLimits: true},

		"int":      {Glyph: "∫", Integral: true},
		"iint":     {Glyph: "∬", Integral: true},
		"iiint":    {Glyph: "∭", Integral: true},
		"iiiint":   {Glyph: "⨌", Integral: true},
		"oint":     {Glyph: "∮", Integral: true},
		"oiint":    {Glyph: "∯", Integral: true},
		"idotsint": {Glyph: "∫⋯∫", Integral: true},

		"lim":    {Glyph: "lim", Named: true, DefaultLimits: true},
		"limsup": {Glyph: "lim sup", Named: true, DefaultLimits: true},
		"liminf": {Glyph: "lim inf", Named: true, DefaultLimits: true},
		"max":    {Glyph: "max", Named: true, DefaultLimits: true},
		"min":    {Glyph: "min", Named: true, DefaultLimits: true},
		"sup":    {Glyph: "sup", Named: true, DefaultLimits: true},
		"inf":    {Glyph: "inf", Named: true, DefaultLimits: true},
		"det":    {Glyph: "det", Named: true, DefaultLimits: true},
		"Pr":     {Glyph: "Pr", Named: true, DefaultLimits: true},
		"gcd":    {Glyph: "gcd", Named: true, DefaultLimits: true},
		"argmax": {Glyph: "arg max", Named: true, DefaultLimits: true},
		"argmin": {Glyph: "arg min", Named: true, DefaultLimits: true},

		"sin":    {Glyph: "sin", Named: true},
		"cos":    {Glyph: "cos", Named: true},
		"tan":    {Glyph: "tan", Named: true},
		"cot":    {Glyph: "cot", Named: true},
		"sec":    {Glyph: "sec", Named: true},
		"csc":    {Glyph: "csc", Named: true},
		"arcsin": {Glyph: "arcsin", Named: true},
		"arccos": {Glyph: "arccos", Named: true},
		"arctan": {Glyph: "arctan", Named: true},
		"sinh":   {Glyph: "sinh", Named: true},
		"cosh":   {Glyph: "cosh", Named: true},
		"tanh":   {Glyph: "tanh", Named: true},
		"coth":   {Glyph: "coth", Named: true},
		"exp":    {Glyph: "exp", Named: true},
		"log":    {Glyph: "log", Named: true},
		"ln":     {Glyph: "ln", Named: true},
		"lg":     {Glyph: "lg", Named: true},
		"arg":    {Glyph: "arg", Named: true},
		"deg":    {Glyph: "deg", Named: true},
		"dim":    {Glyph: "dim", Named: true},
		"hom":    {Glyph: "hom", Named: true},
		"ker":    {Glyph: "ker", Named: true},
		"sgn":    {Glyph: "sgn", Named: true},
		"rank":   {Glyph: "rank", Named: true},
		"tr":     {Glyph: "tr", Named: true},
	}

	accentTable = map[string]AccentKind{
		"hat":                AccentHat,
		"widehat":            AccentWideHat,
		"tilde":              AccentTilde,
		"widetilde":          AccentWideTilde,
		"vec":                AccentVec,
		"bar":                AccentBar,
		"overline":           AccentOverline,
		"underline":          AccentUnderline,
		"dot":                AccentDot,
		"ddot":               AccentDDot,
		"dddot":              AccentDDDot,
		"check":              AccentCheck,
		"breve":              AccentBreve,
		"acute":              AccentAcute,
		"grave":              AccentGrave,
		"mathring":           AccentRing,
		"overbrace":          AccentOverbrace,
		"underbrace":         AccentUnderbrace,
		"overrightarrow":     AccentOverRightArrow,
		"overleftarrow":      AccentOverLeftArrow,
		"overleftrightarrow": AccentOverBothArrow,
		"boxed":              AccentBoxed,
		"cancel":             AccentCancel,
	}

	spacingTable = map[string]float32{
		",":            3.0 / 18.0,
		"thinspace":    3.0 / 18.0,
		":":            4.0 / 18.0,
		">":            4.0 / 18.0,
		"medspace":     4.0 / 18.0,
		";":            5.0 / 18.0,
		"thickspace":   5.0 / 18.0,
		"!":            -3.0 / 18.0,
		"negthinspace": -3.0 / 18.0,
		" ":            6.0 / 18.0,
		"enskip":       0.5,
		"quad":         1.0,
		"qquad":        2.0,
	}

	styleCommandTable = map[string]MathStyle{
		"mathbb":       StyleBlackboard,
		"mathcal":      StyleCalligraphic,
		"mathfrak":     StyleFraktur,
		"mathbf":       StyleBold,
		"boldsymbol":   StyleBold,
		"bm":           StyleBold,
		"textbf":       StyleBold,
		"mathit":       StyleItalic,
		"textit":       StyleItalic,
		"mathrm":       StyleRoman,
		"textrm":       StyleRoman,
		"mathsf":       StyleSans,
		"textsf":       StyleSans,
		"texttt":       StyleMono,
		"mathtt":       StyleMono,
		"text":         StyleText,
		"mbox":         StyleText,
		"operatorname": StyleOperator,
	}

	negatedSymbolTable = map[string]string{
		"=":        "≠",
		"<":        "≮",
		">":        "≯",
		"in":       "∉",
		"equiv":    "≢",
		"subset":   "⊄",
		"subseteq": "⊈",
		"supset":   "⊅",
		"supseteq": "⊉",
		"le":       "≰",
		"leq":      "≰",
		"ge":       "≱",
		"geq":      "≱",
		"sim":      "≁",
		"simeq":    "≄",
		"approx":   "≉",
		"cong":     "≇",
		"parallel": "∦",
		"mid":      "∤",
		"prec":     "⊀",
		"succ":     "⊁",
	}
}

// LookupSymbol resolves a LaTeX control sequence name (without leading "\").
func LookupSymbol(name string) (SymbolInfo, bool) {
	ensureSymbolTables()
	info, ok := symbolTable[name]
	return info, ok
}

func LookupBigOp(name string) (BigOpInfo, bool) {
	ensureSymbolTables()
	info, ok := bigOpTable[name]
	return info, ok
}

func LookupDelimiter(tok string) (DelimKind, bool) {
	switch tok {
	case ".":
		return DelimEmpty, true
	case "(":
		return DelimLParen, true
	case ")":
		return DelimRParen, true
	case "[":
		return DelimLBracket, true
	case "]":
		return DelimRBracket, true
	case "{", "\\{", "\\lbrace":
		return DelimLBrace, true
	case "}", "\\}", "\\rbrace":
		return DelimRBrace, true
	case "|", "\\vert", "\\lvert", "\\rvert":
		return DelimPipe, true
	case "\\|", "\\Vert", "\\lVert", "\\rVert":
		return DelimDoublePipe, true
	case "\\langle":
		return DelimLAngle, true
	case "\\rangle":
		return DelimRAngle, true
	case "\\lfloor":
		return DelimLFloor, true
	case "\\rfloor":
		return DelimRFloor, true
	case "\\lceil":
		return DelimLCeil, true
	case "\\rceil":
		return DelimRCeil, true
	case "/":
		return DelimSlash, true
	case "\\backslash":
		return DelimBackslash, true
	default:
		return DelimNone, false
	}
}

func TransformStyle(style MathStyle, text string) string {
	switch style {
	case StyleDefault, StyleRoman, StyleText, StyleOperator:
		return text
	}
	var b strings.Builder
	b.Grow(len(text) * 2)
	for _, r := range text {
		b.WriteRune(transformRune(style, r))
	}
	return b.String()
}

func transformRune(style MathStyle, r rune) rune {
	switch style {
	case StyleBlackboard:
		return blackboardRune(r)
	case StyleCalligraphic:
		return calligraphicRune(r)
	case StyleFraktur:
		return frakturRune(r)
	case StyleBold:
		return boldRune(r)
	case StyleItalic:
		return italicRune(r)
	case StyleSans:
		return sansRune(r)
	case StyleMono:
		return monoRune(r)
	default:
		return r
	}
}

func blackboardRune(r rune) rune {
	switch r {
	case 'C':
		return 'ℂ'
	case 'H':
		return 'ℍ'
	case 'N':
		return 'ℕ'
	case 'P':
		return 'ℙ'
	case 'Q':
		return 'ℚ'
	case 'R':
		return 'ℝ'
	case 'Z':
		return 'ℤ'
	}
	if r >= 'A' && r <= 'Z' {
		return 0x1D538 + (r - 'A')
	}
	if r >= 'a' && r <= 'z' {
		return 0x1D552 + (r - 'a')
	}
	if r >= '0' && r <= '9' {
		return 0x1D7D8 + (r - '0')
	}
	return r
}

func calligraphicRune(r rune) rune {
	switch r {
	case 'B':
		return 'ℬ'
	case 'E':
		return 'ℰ'
	case 'F':
		return 'ℱ'
	case 'H':
		return 'ℋ'
	case 'I':
		return 'ℐ'
	case 'L':
		return 'ℒ'
	case 'M':
		return 'ℳ'
	case 'R':
		return 'ℛ'
	case 'e':
		return 'ℯ'
	case 'g':
		return 'ℊ'
	case 'o':
		return 'ℴ'
	}
	if r >= 'A' && r <= 'Z' {
		return 0x1D49C + (r - 'A')
	}
	if r >= 'a' && r <= 'z' {
		return 0x1D4B6 + (r - 'a')
	}
	return r
}

func frakturRune(r rune) rune {
	switch r {
	case 'C':
		return 'ℭ'
	case 'H':
		return 'ℌ'
	case 'I':
		return 'ℑ'
	case 'R':
		return 'ℜ'
	case 'Z':
		return 'ℨ'
	}
	if r >= 'A' && r <= 'Z' {
		return 0x1D504 + (r - 'A')
	}
	if r >= 'a' && r <= 'z' {
		return 0x1D51E + (r - 'a')
	}
	return r
}

func boldRune(r rune) rune {
	if r >= 'A' && r <= 'Z' {
		return 0x1D400 + (r - 'A')
	}
	if r >= 'a' && r <= 'z' {
		return 0x1D41A + (r - 'a')
	}
	if r >= '0' && r <= '9' {
		return 0x1D7CE + (r - '0')
	}
	if r >= 'Α' && r <= 'Ω' {
		return 0x1D6A8 + (r - 'Α')
	}
	if r >= 'α' && r <= 'ω' {
		return 0x1D6C2 + (r - 'α')
	}
	return r
}

func italicRune(r rune) rune {
	if r == 'h' {
		return 'ℎ'
	}
	if r >= 'A' && r <= 'Z' {
		return 0x1D434 + (r - 'A')
	}
	if r >= 'a' && r <= 'z' {
		return 0x1D44E + (r - 'a')
	}
	if r >= 'Α' && r <= 'Ω' {
		return 0x1D6E2 + (r - 'Α')
	}
	if r >= 'α' && r <= 'ω' {
		return 0x1D6FC + (r - 'α')
	}
	return r
}

func sansRune(r rune) rune {
	if r >= 'A' && r <= 'Z' {
		return 0x1D5A0 + (r - 'A')
	}
	if r >= 'a' && r <= 'z' {
		return 0x1D5BA + (r - 'a')
	}
	if r >= '0' && r <= '9' {
		return 0x1D7E2 + (r - '0')
	}
	return r
}

func monoRune(r rune) rune {
	if r >= 'A' && r <= 'Z' {
		return 0x1D670 + (r - 'A')
	}
	if r >= 'a' && r <= 'z' {
		return 0x1D68A + (r - 'a')
	}
	if r >= '0' && r <= '9' {
		return 0x1D7F6 + (r - '0')
	}
	return r
}
