# PoC de gêmeo digital fotovoltaico

PoC em Go para estimar a potência esperada de um sistema fotovoltaico, compará-la
com a potência AC observada e analisar déficits persistentes. O replay funciona
offline, lê o CSV em streaming e não altera o contrato da API HTTP existente.

## Perfil do CSV

Gere um perfil antes de preparar a configuração do ativo. Ele registra a
identificação do arquivo (caminho, nome, tamanho e SHA-256), o identificador do
ativo, as datas dos registros, a cadência predominante, duplicatas, linhas fora
de ordem, lacunas e cobertura mensal das colunas. As contagens distinguem
valores vazios, inválidos e zeros; uma leitura válida de potência zero é
preservada.

```powershell
$csv = Read-Host 'Caminho para o arquivo CSV local'
$assetId = Read-Host 'Identificador do ativo'
go run .\cmd\replay -mode profile `
  -input $csv `
  -asset-id $assetId `
  -output '.\replay-output\perfil'
```

O perfil não exige configuração física nem fuso. Para análise, o fuso precisa
ser informado na configuração, pois timestamps sem offset são interpretados
como horário local, sem conversão para UTC. Verifique no perfil a cobertura das
colunas necessárias e escolha períodos que se sobreponham às datas do CSV.

## Análise

Sem `-config`, `analyze` executa uma referência estatística exploratória:

```powershell
$csv = Read-Host 'Caminho para o arquivo CSV local'
go run .\cmd\replay -mode analyze `
  -input $csv `
  -output '.\replay-output\analise'
```

Esse modo ajusta uma regressão da potência AC em função de irradiância
horizontal global (GHI) e temperatura ambiente, usando os intervalos diurnos
válidos do histórico completo. Exige as colunas `timestamp`, `Active_Power`,
`Global_Horizontal_Radiation` e `Weather_Temperature_Celsius`. Não separa
calibração, validação e teste; não emite alertas nem diagnostica falhas. Como o
ajuste usa o histórico inteiro, pode absorver alterações persistentes e não
representa necessariamente uma referência de bom desempenho.

Com `-config`, o replay usa o modelo físico configurado e a regressão comparativa:

```powershell
$csv = Read-Host 'Caminho para o arquivo CSV local'
$config = Read-Host 'Caminho para a configuração JSON do ativo'
go run .\cmd\replay -mode analyze `
  -input $csv `
  -config $config `
  -output '.\replay-output\analise'
```

A configuração JSON descreve o ativo, localização e fuso, geometria,
parâmetros térmicos, períodos ordenados de calibração/validação/teste e regras
de análise. Ela pode ainda registrar eventos operacionais, horário de reparo,
premissas e períodos nomeados para comparação. Períodos de comparação são
opcionais e precisam estar contidos no período de teste. Eventos somente são
excluídos do ajuste e da detecção quando `exclude_from_detection` está ativo.
Configure períodos de referência que sejam confiáveis: eventos desconhecidos
podem contaminar a calibração.

O modelo físico faz transposição isotrópica de GHI/DHI para o plano dos módulos,
estima temperatura de célula com NOCT, calcula potência e aplica o limite AC.
Os parâmetros físicos devem vir de metadados verificados ou ser explicitados
como hipóteses na configuração. A potência medida, o PR e a energia do instante
não são entradas da potência esperada. A regressão é ajustada nos mesmos
intervalos de calibração; os limiares dos modelos são ajustados na validação
para aproximar a frequência-alvo de alertas configurada.

A energia diária integra apenas intervalos adjacentes válidos dentro do limite
de cadência, sem interpolar lacunas. Energia medida e esperada usam os mesmos
intervalos; dias com cobertura inferior ao mínimo configurado são
indeterminados. Os registros medidos originais, inclusive zeros válidos, são
preservados. O alerta exige a quantidade configurada de dias elegíveis
consecutivos acima do limiar. O relatório distingue o primeiro dia do déficit
do dia em que o alerta foi emitido.

## Arquivos gerados

O modo `profile` grava `profile.json`. O modo `analyze` grava:

- `profile.json`: identidade do arquivo e ativo, faixa de datas, cadência,
  duplicatas, ordem, lacunas e cobertura mensal por coluna;
- `daily.csv`: fase, cobertura, energia medida e estimada, déficits, limiares,
  alertas e dias excluídos ou indeterminados;
- `events.csv`: episódios de déficit persistente e eventos operacionais
  fornecidos na configuração;
- `summary.json`: configuração, períodos, parâmetros calibrados, erros MAE e
  viés, frequências de alertas, comparações configuradas e ressalvas;
- `chart.png`: energia diária e déficits, com eixos identificados, alertas e,
  quando configurado, marcador do reparo.

No modo estatístico sem configuração, os arquivos não apresentam rótulos de
falha nem alertas. O resumo identifica a análise como exploratória e informa
que o ajuste foi feito sobre o histórico completo. Os resultados variam com o
CSV e a configuração; não há valores fixos esperados para uma entrada genérica.

O PNG é gerado pelo próprio código usando `image`, `image/draw` e `image/png`
da biblioteca padrão Go.

## API existente

```powershell
go run .\cmd\server
```

O serviço HTTP continua escutando em `:8080` por padrão. Rotas: `GET /healthz`,
`POST /api/v1/assets`, `POST /api/v1/measurements` e
`GET /api/v1/assets/{id}/latest`. Os ativos e as medições ficam em memória.

## Testes

```powershell
go test ./...
go test -race ./...
go vet ./...
```
