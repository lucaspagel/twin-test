# PoC de gêmeo digital para geração fotovoltaica

PoC em Go para estimar a potência esperada de um ativo fotovoltaico, compará-la
com medições observadas e investigar resíduos históricos. A primeira versão
inclui um serviço HTTP e um comando de replay offline para o CSV do DKASC.

## Modelo

O modelo inicial é deliberadamente simples e explicável:

```text
P_esperada = P_nominal * (irradiancia / 1000) *
             (1 + coeficiente_temperatura * (temperatura_modulo - 25))
residuo = P_observada - P_esperada
residuo_pct = 100 * residuo / P_esperada
```

Uma potência esperada negativa é limitada a zero. Um desvio percentual absoluto
maior que `anomaly_threshold_pct` é sinalizado como `underperformance` ou
`overperformance`. O resíduo percentual é zero quando a potência esperada é
zero; nesse caso, o detector não classifica anomalia. As grandezas e parâmetros
devem usar unidades consistentes (kW para potência e W/m² para irradiância).

Este modelo não inclui perdas do inversor, sombreamento, sujeira, orientação,
degradação, clipping ou dinâmica térmica. O coeficiente de temperatura é um
parâmetro do ativo, não uma constante universal. A calibração e validação desses
parâmetros com dados reais são etapas necessárias antes de qualquer uso
operacional.

## Replay histórico do DKASC

O comando `cmd/replay` processa o CSV em ordem cronológica e escreve uma série
com potência observada/esperada e resíduos. Para este baseline v1, usa
`Radiation_Global_Tilted` como irradiância no plano do módulo, configurado como
`-nominal-power-kw 6` (capacidade inferida, a confirmar nos metadados), e
desativa a correção térmica: o arquivo não contém temperatura do módulo.
`Weather_Temperature_Celsius` não é tratado como se fosse temperatura do módulo.

```powershell
go run ./cmd/replay `
  -input 'C:\caminho\93-Site_DKA-M4_A-Phase - Small.csv' `
  -output '.\replay-results.csv' `
  -nominal-power-kw 6 `
  -threshold-pct 15
```

O resumo JSON é enviado a stdout. Registros sem campos obrigatórios ou com
valores inválidos são contados e descartados; linhas CSV sintaticamente
malformadas também são contadas em `malformed_csv_rows` e ignoradas quando o
parser consegue continuar. Irradiância entre -3 e 0 W/m² e
potência entre -0,05 e 0 kW são limitadas a zero, para acomodar ruído noturno
pequeno. Valores fora desses limites são contados como inválidos. A reprodução
falha explicitamente se os timestamps não forem estritamente crescentes.

O indicador `point_anomaly_candidate` é apenas um candidato por amostra usando
o limiar configurado, não um diagnóstico de falha: ainda não há calibração,
persistência temporal nem validação contra eventos operacionais conhecidos.
O modelo físico v2 (posição solar, transposição, IAM e temperatura estimada da
célula) é a próxima etapa; o replay v1 fornece uma referência reproduzível.
Os timestamps de origem não declaram fuso horário; o replay preserva o valor
sem fuso como texto e não o usa para cálculos solares.

## Executar

Requer Go 1.22 ou superior:

```powershell
go test ./...
go run ./cmd/server
```

O servidor escuta em `:8080` por padrão. Para alterar:

```powershell
go run ./cmd/server -addr :8090
```

## Exemplo

Cadastre um inversor de 100 kW:

```powershell
Invoke-RestMethod -Method Post -Uri http://localhost:8080/api/v1/assets `
  -ContentType 'application/json' `
  -Body '{"id":"inverter-1","nominal_power_kw":100,"temperature_coefficient_per_c":-0.004,"anomaly_threshold_pct":15}'
```

Envie uma medição (timestamp RFC 3339):

```powershell
Invoke-RestMethod -Method Post -Uri http://localhost:8080/api/v1/measurements `
  -ContentType 'application/json' `
  -Body '{"asset_id":"inverter-1","timestamp":"2026-01-01T12:00:00Z","irradiance_w_m2":800,"module_temp_c":45,"observed_power_kw":55}'
```

Consulte o resultado mais recente:

```powershell
Invoke-RestMethod -Method Get -Uri http://localhost:8080/api/v1/assets/inverter-1/latest
```

Rotas: `GET /healthz`, `POST /api/v1/assets`,
`POST /api/v1/measurements` e `GET /api/v1/assets/{id}/latest`.
As medições e os ativos ficam apenas em memória e são perdidos ao reiniciar o
processo; persistência, ingestão distribuída e séries temporais estão fora do
escopo desta primeira PoC.
