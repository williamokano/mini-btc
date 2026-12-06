package main

// ActionInfo descreve uma ação avulsa para o painel (campos = argumentos).
type ActionInfo struct {
	ID     string   `json:"id"`
	Label  string   `json:"label"`
	Fields []string `json:"fields"`
	Defs   []string `json:"defaults"`
	Help   string   `json:"help"`
}

var actionCatalog = []ActionInfo{
	{"status", "status", nil, nil, "estado de todos os nós"},
	{"separar", "separar ilhas", []string{"ilha", "ilha"}, []string{"a", "b"}, "remove as pontes entre duas ilhas"},
	{"unir", "unir ilhas", []string{"origem", "destino", "pontes"}, []string{"a", "b", "2"}, "cria K pontes da origem para a rede do destino"},
	{"isolar-tudo", "isolar todas", nil, nil, "remove todas as pontes: split-brain triplo"},
	{"unir-tudo", "unir todas", []string{"pontes"}, []string{"2"}, "A+B e C+A"},
	{"adicionar-no", "adicionar nó", []string{"ilha"}, []string{"a"}, "mais um nó na ilha (descobre pelo DNS seed)"},
	{"remover-no", "remover nó", []string{"ilha"}, []string{"a"}, "remove o nó de número mais alto"},
	{"derrubar-no", "derrubar nó", []string{"nome"}, []string{"a-1"}, "docker stop (dados preservados)"},
	{"religar-no", "religar nó", []string{"nome"}, []string{"a-1"}, "docker start"},
	{"derrubar-ponte", "derrubar uma ponte", []string{"origem", "destino"}, []string{"a", "b"}, "derruba um nó-ponte"},
	{"religar-derrubados", "religar derrubados", nil, nil, "religa todos os nós parados"},
	{"transacoes", "gerar transações", []string{"ilha", "tx/s", "segundos", "% taxa alta"}, []string{"a", "5", "60", "0"}, "txgen numa ilha"},
	{"parar-transacoes", "parar transações", nil, nil, "para todos os geradores"},
	{"pausar-minerador", "pausar minerador", []string{"ilha"}, []string{"a"}, "a ilha para de produzir blocos"},
	{"retomar-minerador", "retomar minerador", []string{"ilha"}, []string{"a"}, ""},
	{"reforcar", "reforçar ilha", []string{"ilha", "threads"}, []string{"c", "4"}, "minerador extra (mais hashrate)"},
	{"tirar-reforco", "tirar reforços", nil, nil, ""},
	{"no-retardatario", "nó do gênesis", nil, nil, "um nó novo entra e sincroniza tudo"},
	{"gasto-duplo", "gasto duplo", []string{"ilha 1", "ilha 2", "carteira", "valor"}, []string{"a", "c", "dave", "20"}, "mesma moeda nas duas ilhas (carteira CLI, sem memória de gastos)"},
	{"conferir-gasto-duplo", "conferir gasto duplo", nil, nil, "qual das duas sobreviveu?"},
	{"trabalho", "trabalho por cadeia", nil, nil, "compara as cadeias concorrentes"},
	{"pontes", "listar pontes", nil, nil, "nós ligados a mais de uma rede"},
}

var scenarios = []Scenario{
	{
		ID: "tres-ilhas", Title: "Três ilhas: descoberta, split-brain e reconciliação",
		Description: "A rede nasce partida em três ilhas, que depois se juntam; por fim um nó novo sincroniza do gênesis.",
		Steps: []Step{
			{"Laboratório do zero", "Sobe 3 ilhas isoladas (4 nós + 1 minerador cada), o monitor e o canal secundário. Cada ilha só conhece o próprio DNS seed.", "reiniciar-lab", nil},
			{"Cada ilha minera o seu ramo", "Sem rota entre as redes, cada ilha acha que é a única. Observe a topologia: três grupos de cores diferentes.", "esperar", []string{"60"}},
			{"Quanto trabalho cada uma tem", "A cadeia 'mais longa' é a de mais TRABALHO acumulado. A ilha B tem 2 threads: deve liderar.", "trabalho", nil},
			{"Unir A + B", "Dois nós de A passam a estar também na rede de B. Os nós se acham pelo DNS seed, comparam trabalho e o ramo mais leve reorganiza.", "unir", []string{"a", "b", "2"}},
			{"C recebe transações", "Enquanto isso, a ilha C (ainda isolada) confirma transações num ramo que vai perder.", "transacoes", []string{"c", "5", "45"}},
			{"Esperar", "", "esperar", []string{"45"}},
			{"Unir C", "C se junta ao pool maior: reorganiza, e as transações dos blocos desfeitos voltam à mempool e são remineradas.", "unir", []string{"c", "a", "2"}},
			{"Nó novo, do gênesis", "Um nó sem nada além do gênesis descobre a rede pelo DNS seed, baixa e valida tudo.", "no-retardatario", nil},
			{"Estado final", "Uma partição, uma ponta: consenso.", "status", nil},
		},
	},
	{
		ID: "split-e-reorg", Title: "Split total; a ilha menor vira a principal (com hashrate, não com transações)",
		Description: "Três ramos com transações próprias; A+B se juntam; C recebe MUITAS tx (não ajuda); C ganha hashrate (ajuda) e vira a principal.",
		Steps: []Step{
			{"Separar tudo", "Remove todas as pontes: split-brain triplo a partir da altura atual (o tronco comum).", "isolar-tudo", nil},
			{"Esperar a partição", "As conexões TCP antigas morrem por timeout; aí a partição aparece no monitor.", "esperar-particao", nil},
			{"Transações em A", "Cada ilha recebe transações próprias, gastando moedas do tronco comum.", "transacoes", []string{"a", "3", "150"}},
			{"Transações em B", "", "transacoes", []string{"b", "3", "150"}},
			{"Transações em C", "", "transacoes", []string{"c", "3", "150"}},
			{"Três ramos crescendo", "Veja três cores na topologia e, no explorador, três ramos saindo do mesmo bloco.", "esperar", []string{"120"}},
			{"Unir A + B (C continua ilhada)", "O ramo mais leve entre A e B reorganiza; as tx dele voltam à mempool e são remineradas.", "unir", []string{"a", "b", "2"}},
			{"Parar as tx de A/B", "A partir daqui só C recebe transações.", "parar-transacoes", nil},
			{"MUITAS transações em C", "20 tx/s, 20% com taxa alta. Isso NÃO dá peso à cadeia: o consenso compara trabalho, não número de transações.", "transacoes", []string{"c", "20", "120", "20"}},
			{"Esperar", "", "esperar", []string{"60"}},
			{"C continua mais leve", "Apesar das transações, C segue com menos trabalho.", "trabalho", nil},
			{"Pausar A", "A alavanca real é hashrate: pausamos os mineradores de A e B...", "pausar-minerador", []string{"a"}},
			{"Pausar B", "", "pausar-minerador", []string{"b"}},
			{"Reforçar C", "...e damos +4 threads para C.", "reforcar", []string{"c", "4"}},
			{"Esperar C liderar", "Quando o trabalho de C passar o de A+B, ela é a cadeia válida 'mais longa' (mesmo com MENOS blocos, se a dificuldade dela for maior).", "esperar-lider", []string{"c"}},
			{"Unir C", "A+B reorganizam para a cadeia de C: desfazem tudo desde o split e as tx deles voltam à mempool.", "unir", []string{"c", "a", "2"}},
			{"Voltar ao normal", "", "retomar-minerador", []string{"a"}},
			{"", "", "retomar-minerador", []string{"b"}},
			{"", "", "tirar-reforco", nil},
			{"Estado final", "", "status", nil},
		},
	},
	{
		ID: "pontes", Title: "Pontes: ponto único de falha vs. várias rotas",
		Description: "Com 1 ponte por par, derrubá-la parte a rede. Com 2+, os nós rebalanceiam e nada acontece.",
		Steps: []Step{
			{"Separar tudo", "", "isolar-tudo", nil},
			{"Unir com UMA ponte por par", "Cada par de ilhas fica ligado por um único nó: um vértice de corte.", "unir-tudo", []string{"1"}},
			{"Quem são as pontes", "", "pontes", nil},
			{"Derrubar a ponte A↔B", "Sem rota física, nenhum algoritmo P2P salva: a rede se parte.", "derrubar-ponte", []string{"a", "b"}},
			{"Observar o split", "", "esperar", []string{"45"}},
			{"Religar", "Ao voltar, a ponte reconecta as ilhas e o ramo mais leve reorganiza.", "religar-derrubados", nil},
			{"Agora com DUAS pontes por par", "Várias rotas independentes (como provedores diferentes).", "unir-tudo", []string{"2"}},
			{"Quem são as pontes", "", "pontes", nil},
			{"Derrubar uma ponte A↔B", "", "derrubar-ponte", []string{"a", "b"}},
			{"Derrubar uma ponte C↔A", "Os nós que estavam ligados às pontes caídas procuram as restantes (rebalanceamento por grupos de rede).", "derrubar-ponte", []string{"c", "a"}},
			{"Observar: sem split", "", "esperar", []string{"45"}},
			{"Religar", "", "religar-derrubados", nil},
		},
	},
	{
		ID: "gasto-duplo", Title: "Gasto duplo durante uma partição",
		Description: "A mesma moeda é gasta em duas ilhas. Cada recebedor vê confirmações; na reconciliação, só uma sobrevive.",
		Steps: []Step{
			{"Unir tudo", "Ponto de partida: rede unificada (todos com o mesmo tronco).", "unir-tudo", []string{"2"}},
			{"Isolar C", "C fica sem rota para o resto.", "separar", []string{"c", "a"}},
			{"Esperar a partição", "", "esperar-particao", nil},
			{"Gasto duplo", "Uma carteira SEM memória de gastos (a CLI, como faria um pagador malicioso) gasta a mesma moeda: para alice em A e para bob em C.", "gasto-duplo", []string{"a", "c", "dave", "20"}},
			{"Confirmações dos dois lados", "Alice e bob veem confirmações. Observe também os alertas ⚠ do lado menor (detector de partição + canal secundário).", "esperar", []string{"90"}},
			{"Quem vai vencer?", "", "trabalho", nil},
			{"Reconectar", "A regra do maior trabalho escolhe UMA história.", "unir", []string{"c", "a", "2"}},
			{"Resultado", "Uma das transações continua confirmada; a outra deixou de existir. Quem a recebeu perdeu, com qualquer número de confirmações.", "conferir-gasto-duplo", nil},
		},
	},
	{
		ID: "mercado-de-taxas", Title: "Mercado de taxas: fila e leilão por espaço no bloco",
		Description: "Blocos limitados a 50 tx (política dos mineradores); 20% das tx pagam 50x mais. Quanto cada nível espera?",
		Steps: []Step{
			{"Unir tudo", "", "unir-tudo", []string{"2"}},
			{"Muitas transações em A", "15 tx/s contra ~5 tx/s de capacidade (50 tx a cada ~10 s): a fila cresce. 20% pagam taxa alta.", "transacoes", []string{"a", "15", "90", "20"}},
			{"Esperar", "Observe no explorador a mempool ordenada por taxa/byte e os blocos levando primeiro as caras.", "esperar", []string{"150"}},
			{"Análise", "Espera em blocos e segundos por nível de taxa, e a composição de cada bloco.", "mercado-de-taxas", []string{"a"}},
		},
	},
}
