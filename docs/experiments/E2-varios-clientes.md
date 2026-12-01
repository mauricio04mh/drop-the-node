# E2 · Varios clientes a la vez durante la caída de un almacén

Experimento controlado de la Fase 1. Completa E1, que usó un solo cliente: aquí varios clientes reproducen la misma pista al mismo tiempo, cada uno como un proceso distinto, y se provoca un fallo en los almacenes mientras suena.

Las predicciones de este documento se escribieron **antes** de ejecutar el experimento.

## Pregunta

E1 mostró que un cliente no tiene cortes con hasta 2 almacenes caídos, y que la ráfaga del arranque duplica lecturas sin que falle nada (el 21 % de las lecturas de los primeros 0,5 s). Dejó sin medir qué pasa cuando hay más de un cliente:

1. ¿Sigue sin haber cortes con varios clientes y un fallo a la vez?
2. ¿Cuánto crece la ráfaga del arranque con el número de clientes, y llega a afectar al tiempo hasta empezar a sonar?
3. ¿Cada cliente decide por su cuenta, con su propio detector, o el fallo de un almacén hace que se comporten de forma distinta cuantos más son?

## Escenario

Cinco almacenes (S = 5, N = 3) en una sola máquina, cada uno un actor de Ray en su propio proceso. K clientes, cada uno un **proceso aparte** con su propio driver de Ray y su propio `RayCluster`, como si K personas ejecutaran `dtn play`. Todos reproducen **la misma pista** sin altavoces (`HeadlessOutput`, reloj de 48 kHz a velocidad real) y empiezan a la vez: el experimento espera a que todos estén conectados y les da la señal de salida común.

Usar la misma pista es el caso desfavorable: todos piden los mismos objetos y, como la colocación depende solo del identificador, a los mismos almacenes. Es lo que ocurre cuando una pista es popular.

| Caso | Fallo, en el segundo 12 de la reproducción | Qué representa |
|---|---|---|
| G0 | Ninguno | Referencia: la carga de K clientes sin fallo |
| G1 | `kill -9` del almacén que más segmentos sirve a partir de ese momento, unos 70 ms antes de una ronda de peticiones | Caída de proceso que los clientes sí ven; Ray lo reinicia |
| G2 | Se quitan para siempre los dos almacenes que más segmentos sirven | El máximo que se promete tolerar (F = 2), con carga |

K = 1, 4 y 8 clientes. Con K = 1 los tres casos son equivalentes a F0, F2 y F5 de E1, así que sirven de comprobación cruzada.

En G1 el fallo cae justo antes de una ronda de peticiones (los segmentos se piden en los segundos pares de la reproducción), de modo que las lecturas de todos los clientes encuentran el almacén caído. En E1 esto es el caso F2; aquí se prueba con muchos clientes pidiendo a la vez.

## Carga

La misma pista que en E1: un tono de 60 s, recodificado a Opus 128 kbit/s en segmentos fMP4 de 2 s (31 segmentos). Antes de cada repetición se arrancan almacenes nuevos y vacíos y se sube la pista, así que ninguna repetición hereda estado de otra. Tres repeticiones por combinación, intercaladas: 3 × 3 × 3 = 27 ejecuciones de unos 75 s.

## Afirmaciones bajo prueba

- **Corrección:** el audio que recibe el decodificador de cada cliente es idéntico byte a byte al guardado al subir, o la reproducción de ese cliente termina con un error. Nunca se salta un segmento.
- **Objetivo:** con como mucho 2 almacenes caídos, ningún cliente tiene cortes, aunque haya varios a la vez.
- **Independencia de los clientes:** cada cliente tiene su propio detector de fallos y no comparte estado con los demás. Lo que hace cada uno ante un fallo no depende de cuántos más haya.

## Predicción

| Medida | Predicción | Por qué |
|---|---|---|
| Corrección | Audio idéntico en el 100 % de los clientes de todos los casos | Cada segmento se comprueba contra su SHA-256 antes de entregarlo; no depende de la carga |
| Cortes | 0 en todos los clientes de G0, G1 y G2, con K = 1, 4 y 8 | En E1 cambiar de fuente costó 2–25 ms frente a 16 s de búfer. Aunque la carga multiplicara esa latencia por diez, quedaría muy por debajo |
| Tiempo hasta sonar | K = 1: unos 0,07 s (como en E1). K = 8: mediana por debajo de 1 s y ningún cliente por encima de 2 s | Con 8 clientes se piden a la vez unas 250 lecturas sobre 5 almacenes; si cada una cuesta ~2 ms y se atienden en cola, la espera ronda los 100 ms |
| Ráfaga del arranque (G0) | La fracción de lecturas duplicadas en los primeros 0,5 s es **mayor con K = 8 que con K = 1** (en E1, 21 %), y la latencia mediana de esas lecturas es **al menos el doble** | El retraso de duplicación se aprende en reposo (~2 ms); cuantos más clientes piden a la vez, más tarda cada lectura y más se superan ese plazo |
| Régimen normal (G0) | Latencia p95 por debajo de 50 ms con cualquier K | Tras el arranque cada cliente pide un segmento cada 2 s: con 8 clientes son 4 lecturas por segundo en total |
| G1, `kill -9` | Ningún corte. Cada cliente cambia de fuente como mucho 2 veces tras el fallo, por `hedged` o `error`. Ray devuelve el almacén en 0,5–2 s y después vuelve a servir lecturas | En E1 (F2) hubo 1 cambio por cliente y Ray tardó 0,51–0,52 s. Con carga puede tardar algo más |
| G2, dos almacenes quitados | Ningún corte. Cambios de fuente por cliente en el mismo rango que en E1 (F5: 13), **sin depender de K** (±30 %) | Cada cliente tiene su detector y se entera por su cuenta: 2 `error` y el resto `suspect` |

## Configuración

Todos los parámetros con su valor por defecto: `DTN_BUFFER_SECONDS=16`, `DTN_PREROLL_SECONDS=4`, `DTN_GIVE_UP_SECONDS=30`, `DTN_SEGMENT_SECONDS=2`, retraso de duplicación adaptativo, plazo de sospecha entre 200 y 2000 ms. Ray 2.58; Python, `ffmpeg`, CPU y sistema los registra el script en `environment.json`.

Para repetirlo, desde `prototype/`, con el sistema parado:

```bash
python -m experiments.concurrent_clients --out ../docs/experiments/E2-resultados
python -m experiments.concurrent_clients --summarize ../docs/experiments/E2-resultados
```

## Disparador del fallo

`prototype/experiments/concurrent_clients.py` lanza los K clientes como procesos independientes (`--worker`). Cada uno se conecta a Ray, abre la reproducción y avisa de que está listo. Cuando lo están todos, el experimento da la hora de salida (1 s más tarde) y los clientes empiezan a la vez. En el segundo 12 después de esa hora, el experimento envía `kill -9` al proceso del almacén (G1) o llama a `ray.kill(no_restart=True)` sobre dos almacenes (G2).

«Los que más segmentos sirven» son los primeros del orden de colocación para más segmentos de los que se piden a partir del segundo 12.

## Evidencia recogida

En `E2-resultados/`, una línea JSON por repetición con el fallo y, **por cada cliente**: el resumen de la sesión, todos sus eventos con su tiempo desde la salida común, todas sus lecturas (segmento, almacén preferido, almacén que respondió, motivo y latencia) y si el audio coincide con el guardado. Si un cliente no da resultado, queda registrado con las últimas líneas de su error.

## Resultado observado

27 ejecuciones (3 números de clientes × 3 casos × 3 repeticiones, intercaladas), todas a velocidad real, el 30 nov 2026, en una máquina de 12 CPU con Python 3.12, Ray 2.58 y `ffmpeg` 6.1.1 (`E2-resultados/environment.json`). En total hubo 117 reproducciones (9 con 1 cliente, 36 con 4 y 72 con 8); cada fila de la tabla suma las 3 repeticiones. La tabla sale de `python -m experiments.concurrent_clients --summarize ../docs/experiments/E2-resultados`.

| Clientes | Caso | Clientes terminados | Cortes | Audio idéntico | Tiempo hasta sonar (s, mediana / máx.) |
|---|---|---|---|---|---|
| 1 | G0 | 3/3 | 0 | 3/3 | 0,059 / 0,085 |
| 1 | G1 | 3/3 | 0 | 3/3 | 0,054 / 0,058 |
| 1 | G2 | 3/3 | 0 | 3/3 | 0,058 / 0,064 |
| 4 | G0 | 12/12 | 0 | 12/12 | 0,086 / 0,098 |
| 4 | G1 | 12/12 | 0 | 12/12 | 0,089 / 0,125 |
| 4 | G2 | 12/12 | 0 | 12/12 | 0,089 / 0,120 |
| 8 | G0 | 24/24 | 0 | 24/24 | 0,152 / 0,178 |
| 8 | G1 | 24/24 | 0 | 24/24 | 0,143 / 0,235 |
| 8 | G2 | 24/24 | 0 | 24/24 | 0,139 / 0,216 |

**Carga sin fallo (G0).** «Arranque» son los primeros 0,5 s; «régimen normal», de los 3 s en adelante.

| Clientes | Lecturas del arranque | Servidas por otra réplica | Latencia del arranque (ms, mediana / p95) | Latencia en régimen normal (ms, mediana / p95 / máx.) | Cambios de fuente al arrancar, por cliente |
|---|---|---|---|---|---|
| 1 | 30 | 0 (0 %) | 4,3 / 8,6 | 4,8 / 5,8 / 6,0 | 0 |
| 4 | 120 | 25 (21 %) | 8,7 / 17,2 | 3,5 / 5,6 / 6,5 | 1–3 |
| 8 | 240 | 85 (35 %) | 53,0 / 99,7 | 3,4 / 5,2 / 7,8 | 0–6 |

**Tras el fallo.**

| Clientes | Caso | Cambios de fuente por cliente | Motivos (suma de 3 repeticiones) | Ray devolvió el almacén en |
|---|---|---|---|---|
| 1 | G1 | 1 | `hedged` 3 | 0,52 s |
| 4 | G1 | 1 | `hedged` 12 | 0,52 s |
| 8 | G1 | 1 | `hedged` 24 | 0,52 s |
| 1 | G2 | 13 | `error` 6, `suspect` 33 | — |
| 4 | G2 | 13 | `error` 24, `suspect` 132 | — |
| 8 | G2 | 13 | `error` 48, `suspect` 264 | — |

En las 9 repeticiones de G1, el almacén reiniciado sirvió después de volver todas las lecturas que lo prefieren (7 por cliente).

### Contraste con la predicción

| Medida | Predicción | Observado | ¿Se cumplió? |
|---|---|---|---|
| Corrección | Audio idéntico en el 100 % | 117 de 117 | Sí |
| Cortes | 0 en todos | 0 en las 27 ejecuciones | Sí |
| Tiempo hasta sonar | K = 1 unos 0,07 s; K = 8 mediana < 1 s y máximo < 2 s | 0,06 s; mediana 0,14–0,15 s y máximo 0,24 s | Sí, con mucho margen |
| Ráfaga del arranque | Más duplicados con K = 8 que con K = 1; latencia al menos el doble | 0 % → 21 % → 35 %; la mediana pasa de 4,3 a 53 ms (12 veces) | Sí |
| Régimen normal | p95 < 50 ms | p95 ≤ 5,8 ms con cualquier K | Sí, y no crece con K |
| G1 | Sin cortes, ≤ 2 cambios por cliente, Ray devuelve el almacén en 0,5–2 s y vuelve a servir | 1 cambio (`hedged`) por cliente, 0,52 s, y lo sirvió todo | Sí |
| G2 | Sin cortes; cambios por cliente como en E1 (13), sin depender de K | 13 por cliente con K = 1, 4 y 8: 2 `error` y 11 `suspect` | Sí |

### Hallazgos

1. **La ráfaga del arranque crece con los clientes, pero no afecta a nada que importe.** Con 8 clientes, 35 de cada 100 lecturas del arranque se duplican y su latencia mediana es 53 ms, 12 veces la de un cliente. Aun así, el tiempo hasta sonar es 0,14 s y no hay ni un corte: el coste está en carga extra sobre los almacenes, no en el audio. Es la confirmación medida de lo que E1 anticipó en su hallazgo 1.
2. **La ráfaga depende de cuánto compite la máquina, no solo del número de clientes.** Con un cliente, E1 (máquina de 2 CPU) tuvo un 21 % de lecturas duplicadas al arrancar y aquí (12 CPU) un 0 %. Con 4 clientes aquí se vuelve a un 21 %.
3. **Tras el arranque, los clientes no se notan entre sí.** La latencia de una lectura en régimen normal es de 3–5 ms con 1, 4 u 8 clientes: cada cliente pide un segmento cada 2 s, y los almacenes lo atienden sin cola.
4. **Cada cliente reacciona al fallo por su cuenta, igual que si estuviera solo.** El número de cambios de fuente por cliente (1 en G1, 13 en G2) no varía con K. Como cada cliente tiene su propio detector, el trabajo extra que causa un fallo crece de forma lineal con los clientes (8 × 13 cambios con 8 clientes), sin que se coordinen ni se estorben.

