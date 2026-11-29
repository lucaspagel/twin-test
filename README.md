# PoC de gêmeo digital fotovoltaico

PoC em Go para estimar a potência esperada de um arranjo fotovoltaico, comparar
essa estimativa com a potência AC observada e avaliar se um déficit diário
persistente aparece antes e diminui depois de um evento de reparo. O comando de
replay é offline e lê o CSV em streaming; a API HTTP original continua
disponível sem mudança de contrato.

## Perfil do CSV

Antes de configurar o modelo, gere um perfil. O perfil identifica o arquivo por
caminho, nome, tamanho e SHA-256; registra ativo, intervalo de timestamps,
cadência predominante, duplicatas, linhas fora de ordem e lacunas; e contabiliza
por mês as colunas presentes, vazias, inválidas e numericamente iguais a zero.
Assim, zero de potência é uma medição observada, não um valor ausente.

```powershell
$csv = Read-Host 'Caminho para o arquivo CSV local'
$assetId = Read-Host 'Identificador do ativo'
go run .\cmd\replay -mode profile `
  -input $csv `
  -asset-id $assetId `
  -output '.\replay-output\perfil'
```

O perfil não precisa de configuração física nem fuso, pois as datas do CSV são
mantidas como timestamps locais sem offset. Para análise, o fuso é obrigatório
no JSON de configuração. Não interprete esses timestamps como UTC.

## Análise/replay

Uma configuração de referência para o sistema Site 28 está em
[`configs/dka-m18-site28.json`](configs/dka-m18-site28.json). Ela usa:

- 5,6 kW DC e inversor de 6 kW AC;
- inclinação de 20° e azimute 0° (norte solar);
- `Australia/Darwin` para interpretar o horário local sem offset;
- 2014–2016 para calibração, janeiro–19 de maio de 2017 para validação e
  20 de maio de 2017–17 de maio de 2020 para teste. O DKASC situa a falha entre
  20 e 25/05/2017; a PoC não escolhe um dia exato nem calcula atraso desde essa
  data. O dia 18/05/2020 fica fora da análise por ser a data em que o DKASC
  registra o fechamento do Site 28.

Os dados do sistema e a nota do reparo vêm da [página oficial do Site 28 no
DKASC](https://dkasolarcentre.com.au/source/alice-springs/dka-m18-a-phase).
Ela informa que somente 87,5% da capacidade estava disponível entre
25/05/2019 e 20/12/2019 e que o problema foi corrigido por volta das 9h locais
de 20/12/2019. A mesma nota narra uma interrupção entre 20 e 25/05/2017, mas
não permite fixar o início exato; esse intervalo é contextual, não uma base para
calcular atraso. O dia 20/12/2019 é misto e fica fora das comparações diárias
pré/pós-reparo.

```powershell
$csv = Read-Host 'Caminho para o arquivo CSV local'
$config = Read-Host 'Caminho para a configuração JSON do ativo'
go run .\cmd\replay -mode analyze `
  -input $csv `
  -config $config `
  -output '.\replay-output\analise'
```

O modo `analyze` exige uma configuração JSON coerente com o ativo, o fuso dos
timestamps, a geometria e os períodos analisados. O arquivo
[`configs/dka-m18-site28.json`](configs/dka-m18-site28.json) é específico para
o Site 28; não o use sem revisão para representar outro sistema.
O perfil serve para inspecionar um CSV antes dessa configuração. Já a análise
espera colunas reconhecidas pelo nome, como `timestamp`, `Active_Power`,
`Global_Horizontal_Radiation`, `Diffuse_Horizontal_Radiation` e
`Weather_Temperature_Celsius`; cabeçalhos diferentes precisam ser mapeados antes
da análise.

A configuração é explícita e editável. As coordenadas incluídas são aproximações
de Alice Springs; NOCT, coeficiente térmico CdTe e albedo são hipóteses
provisórias, destacadas no resumo e no próprio arquivo. Confirme coordenadas e
datasheet do módulo FS-387 antes de interpretar os resultados como conclusivos.
Como a geometria do sensor POA não está documentada e sua cobertura no histórico
é descontínua, o modelo usa transposição isotrópica de GHI/DHI, posição solar,
inclinação e azimute; não usa potência observada, PR nem energia como entrada
da previsão.

O modelo físico estima temperatura de célula com uma relação NOCT e potência DC
com irradiância no plano e coeficiente térmico, aplica um fator de escala
calibrado somente no período de referência e limita a saída ao inversor AC. A
referência comparativa é uma regressão calibrada nos mesmos intervalos de
referência, usando irradiância transposta e temperatura ambiente. Os limiares
diários dos dois modelos são escolhidos separadamente na validação para
aproximar a mesma frequência-alvo de alertas. O alerta exige o número
configurado de dias elegíveis consecutivos acima do limiar.

Energia diária é integrada por trapézios somente entre observações adjacentes
válidas, com o mesmo conjunto de intervalos para medido e previsto. Lacunas não
são interpoladas. Dias abaixo da cobertura mínima configurada são
indeterminados. Os registros elétricos originais, inclusive potência zero, não
são substituídos por dados previstos. Na configuração de referência do Site 28,
o CSV usado não tem vento válido; nesse caso, o modelo térmico usa temperatura
ambiente e irradiância, sem vento. Outros CSVs podem ter cobertura diferente,
que deve ser verificada no perfil.

## Arquivos gerados

Execute os comandos a partir da raiz do repositório, com Go instalado. O modo
`profile` imprime o perfil JSON no terminal e grava `profile.json` no diretório
indicado. O modo `analyze` imprime o resumo JSON e grava os arquivos abaixo.
Os valores e conclusões dependem do CSV e da configuração: não há números de
desempenho fixos esperados para uma entrada genérica.

- `profile.json`: identificação do arquivo e ativo, datas inicial/final,
  cadência, duplicatas, ordem das linhas, lacunas e cobertura mensal por coluna.
  As contagens separam valores vazios, zeros e valores não numéricos;
- `daily.csv`: uma linha por dia, com fase (calibração/validação/teste),
  cobertura e intervalos válidos, energia medida e prevista pelos dois modelos,
  déficits, limiares e alertas. Também diferencia o primeiro dia do déficit do
  dia de emissão do alerta e marca dias indeterminados/excluídos;
- `events.csv`: episódios de déficit persistente e eventos operacionais
  configurados, com datas, limiar, descrição, fonte e indicação de exclusão;
- `summary.json`: classificação da análise, arquivo e ativo, configuração e
  períodos usados, parâmetros calibrados, erros MAE/viés, frequência de
  alertas e agregados de energia/déficit nos períodos aplicáveis, além de
  premissas e ressalvas;
- `chart.png`: série diária de energia e déficit, alertas e linha vertical na
  data do reparo, com eixos rotulados em energia diária (kWh), déficit diário
  (%) e data local. No gráfico, azul/vermelho/verde indicam observado/físico/
  regressão; o painel inferior mostra os déficits e os limiares.

O PNG é desenhado pelo próprio código usando os pacotes da biblioteca padrão
Go `image`, `image/draw` e `image/png`; não há dependência externa de gráficos.

As notas operacionais do DKASC não são exaustivas. Uma falta de leitura é
desconhecida, não uma interrupção confirmada. Interrupções de rede conhecidas
com intervalo definido são excluídas do ajuste/detecção e registradas; lacunas
de sensor são marcadas como observações de cobertura, não como falhas físicas
confirmadas. A análise continua exploratória até que os parâmetros provisórios
sejam confirmados e os alertas sejam verificados contra eventos independentes.

## API existente

```powershell
go run ./cmd/server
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
