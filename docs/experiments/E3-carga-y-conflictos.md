# E3 · Carga, sobrecarga y operaciones en conflicto

Experimento controlado de la versión nativa. E2 midió hasta 8 clientes en el prototipo y dejó sin medir qué pasa cuando los almacenes se saturan. Aquí se mide con nodos reales, y se comprueba además qué ocurre cuando varios clientes hacen a la vez operaciones que se contradicen.

Las predicciones de este documento se escribieron **antes** de ejecutar el experimento.

**Escenarios del curso:** F0 (línea base), F16 (sobrecarga), F17 (amplificación por reintentos) y F12 (escrituras en conflicto).

## Preguntas

1. ¿Cuántos clientes pueden reproducir a la vez la misma pista sin cortes, mientras otros suben y buscan?
2. Cuando se pide más de lo que los almacenes admiten, ¿el trabajo queda acotado, o los reintentos lo multiplican? ¿Se toma por caído a un almacén que solo está ocupado?
3. Si a la vez se sube y se retira la misma grabación, ¿puede reaparecer una pista cuya retirada ya se confirmó?

## Escenario

Cinco nodos (S = 5, N = 3) levantados con `cluster.sh`, cada uno en su contenedor, con su dirección y su disco, y con TLS mutuo. Los clientes usan la misma biblioteca que `dtn`, cada uno con sus conexiones, su detector y su presupuesto de reintentos.

| Caso | Carga | Escenario del curso |
|---|---|---|
| L1, L8, L32 | 1, 8 o 32 oyentes empiezan a la vez la misma pista de 24 s, mientras un cliente sube pistas y otro busca sin parar | F0, con carga mixta y objetos muy pedidos |
| S1, S8, S32 | 1, 8 o 32 clientes con 8 lecturas en curso cada uno (8, 64 o 256 en total) durante 15 s, sin pausa entre una y otra. Los almacenes admiten 40 en total. Al mismo tiempo, un oyente reproduce la pista | F16 y F17 |
| U8 | 8 clientes suben a la vez una pista distinta de 12 s cada uno | F16, con escrituras |
| C | 12 rondas. En cada una coinciden, con un desfase al azar de hasta 400 ms, dos repeticiones de una subida, otra subida del mismo audio con otro título, y dos retiradas (de la grabación, o una de la grabación y otra de solo la pista; en una de cada tres rondas, ninguna). Tres clientes buscan sin parar y un oyente reproduce la pista que se retira | F12 |

## Afirmaciones bajo prueba

- **Corrección:** un almacén nunca tiene más de `DTN_STORE_CONCURRENCY` peticiones en curso.
- **Corrección:** una búsqueda completa que empieza después de confirmarse una retirada no devuelve la pista, ni otra con la misma grabación si se retiró la grabación.
- **Corrección:** una subida que empieza después de confirmarse la retirada de su grabación no se confirma.
- **Corrección:** una pista confirmada y no retirada aparece en toda búsqueda completa posterior.
- **Objetivo:** un almacén ocupado no se da por perdido, y sus réplicas no se copian a otros.
- **Objetivo:** al escribir, la saturación no saca réplicas de su sitio: quedan en los N primeros del orden de colocación.
- **Objetivo:** los intentos de un cliente no superan sus primeras peticiones en más de `DTN_RETRY_BUDGET` más el mínimo, **salvo** los reintentos espaciados a un almacén saturado y los que sustituyen a una réplica que falló.

## Predicción

| Medida | Predicción | Por qué |
|---|---|---|
| L1, L8, L32: cortes | 0 en todos los oyentes | Pasado el arranque, 32 oyentes piden 16 segmentos por segundo en total, muy por debajo de lo que admiten los almacenes |
| L32: tiempo hasta sonar | Mediana por debajo de 1 s y ninguno por encima de 3 s | 32 × 8 lecturas a la vez superan las 40 plazas: habrá rechazos y esperas de decenas o cientos de ms |
| L1: rechazos | Ninguno o casi | Un cliente pide 8 segmentos, repartidos entre 5 almacenes |
| S1: amplificación (intentos / lecturas) | Menos de 1,2 | 8 lecturas en curso caben en los almacenes; solo quedan las duplicaciones, que limita el presupuesto |
| S8 y S32: amplificación | Por encima de 1,2, y mayor en S32 que en S8 | Los reintentos a un almacén saturado se espacian, pero el presupuesto no los impide |
| S8 y S32: lecturas servidas por segundo | S32 mantiene al menos el 70 % de S8 | Rechazar cuesta mucho menos que servir, así que no debería hundirse |
| S1, S8, S32: errores | Ninguna lectura falla en S1 y S8; en S32, menos del 1 %, y solo `Unavailable` | La espera entre reintentos llega como mucho a 1 s y cada lectura tiene 5 s |
| S32: el oyente | Sin cortes | Tiene 16 s de búfer y cada fragmento, 30 s para llegar |
| Máximo de peticiones en curso | 8 en S8 y S32, nunca 9 | El límite se comprueba con un cerrojo antes de empezar |
| Almacenes dados por perdidos, copias de reparación | 0 y 0 | `ping` no cuenta para el límite |
| Recuperación tras S32 | La latencia p95 vuelve a menos del doble de la de S1 en 5 s | No hay colas que vaciar |
| U8 | Las 8 subidas terminan, con 3 copias de cada objeto y todas en su sitio | Un almacén saturado se reintenta en vez de sustituirse |
| C: violaciones de las afirmaciones de corrección | 0 | La lápida es monótona, y la subida la consulta antes de escribir |
| C: subidas simultáneas a una retirada | Unas terminan bien y otras con `Conflict`; en los dos casos la pista no se ve al acabar la ronda | Depende de si la consulta de lápidas ocurre antes o después |
| C: el oyente de la pista retirada | Termina sin cortes; después, volver a reproducirla da `NotFound` | Una reproducción empezada termina normalmente |

## Configuración

Todos los parámetros con su valor por defecto: `DTN_STORE_CONCURRENCY=8`, `DTN_RETRY_BUDGET=0.2`, `DTN_HEDGE_MIN_MS=20`, `DTN_TIMEOUT_MIN_MS=200`, `DTN_TIMEOUT_MAX_MS=2000`.

Para repetirlo, desde `native/`:

```bash
DTN_E2E=1 DTN_RESULTS=results.jsonl go test -count=1 -v -timeout 30m -run 'Load|Overload|Burst|Conflict' ./tests
```
