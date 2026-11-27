# PoC de gêmeo digital para geração fotovoltaica

Serviço HTTP em Go que estima a potência AC esperada de um ativo fotovoltaico a
partir da irradiância e da temperatura do módulo. A PoC compara essa estimativa
com a potência observada, calcula o resíduo e sinaliza desvios acima de um
limiar configurável.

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
