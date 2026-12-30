# E4 · Carga, sobrecarga y operaciones en conflicto

Experimento controlado de la versión nativa. E2 midió hasta 8 clientes en el prototipo y dejó sin medir qué pasa cuando los almacenes se saturan. Aquí se mide con nodos reales, y se comprueba además qué ocurre cuando varios clientes hacen a la vez operaciones que se contradicen.

Las predicciones se escribieron **antes** de medir cada caso, en dos tandas (ver «Predicciones de la ampliación»). Cada una tiene su propio commit, anterior a los resultados.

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

### Predicciones de la ampliación

Tras la primera ejecución se compararon los casos con lo que debía cubrir el experimento y faltaban cuatro cosas: oyentes con pistas distintas, cómo se reparte la carga entre almacenes, cuánto tarda un rechazo y la sobrecarga con un nodo apagado. Estas predicciones se escribieron el 29 de diciembre, antes de programar y medir esos casos, pero conociendo ya los resultados de los demás.

| Caso | Carga |
|---|---|
| D8, D32 | Como L8 y L32, pero cada oyente reproduce una pista distinta |
| S32K | Como S32, con el almacén que guarda más fragmentos de la pista apagado (`kill`) desde el principio hasta que acaba la carga. Quedan 32 plazas |
| S8B, S32B | Como S8 y S32, con los clientes sin límite de reintentos (`DTN_RETRY_BUDGET=100`). Es el control: muestra qué evita el presupuesto |

| Medida | Predicción | Por qué |
|---|---|---|
| D8 y D32: cortes | 0 | Es la misma cantidad de lecturas que en L8 y L32 |
| D32: tiempo hasta sonar | Parecido al de L32 (entre la mitad y el doble) | En L32 parece mandar la CPU de la máquina, no qué pista se pide |
| D32: reparto de lecturas | El almacén más cargado sirve menos del 30 % (lo ideal es el 20 %) | Con cientos de objetos, el orden de colocación se promedia |
| L32: reparto de lecturas | Los cinco almacenes sirven lecturas, y el más cargado menos del 40 % | Cada fragmento tiene su propia colocación, así que una pista no vive en tres almacenes. Son solo unos 15 objetos y el reparto es peor que en D32 |
| Tiempo de un rechazo, visto por el cliente, en S8 | Mediana menor que la de una lectura servida | El almacén rechaza sin tocar el disco ni enviar datos |
| Tiempo de un rechazo en S32 | Mediana por debajo de 50 ms | Lo que tarde será de la CPU compartida y no del almacén |
| Intentos de más que no siguen a un rechazo, en S8 y S32 | Menos del 20 % de las lecturas | Es lo que limita el presupuesto |
| S32K: errores | Menos del 1 %, y solo `Unavailable` | De cada fragmento quedan al menos dos copias |
| S32K: el oyente | Sin cortes | Tiene 16 s de búfer |
| S32K: lecturas por segundo | Más del 50 % de las de S32 | Queda el 80 % de las plazas y se pierde tiempo esperando al almacén apagado |
| S8B: amplificación | Mayor que en S8 | Nada frena las duplicaciones |
| Datos incorrectos, en todos los casos | 0 | Cada lectura comprueba el hash |

## Configuración

Todos los parámetros con su valor por defecto: `DTN_STORE_CONCURRENCY=8`, `DTN_RETRY_BUDGET=0.2`, `DTN_HEDGE_MIN_MS=20`, `DTN_TIMEOUT_MIN_MS=200`, `DTN_TIMEOUT_MAX_MS=2000`.

Para repetirlo, desde `native/`:

```bash
DTN_E2E=1 DTN_RESULTS=results.jsonl go test -count=1 -v -timeout 30m -run 'Load|Overload|Refuses|Burst|Conflict' ./tests
```

## Evidencia recogida

En `E4-resultados/`, una línea JSON por caso y repetición:

- `results.jsonl`: los resultados de este documento.
- `primera-ejecucion.jsonl`: L y S el 27 de diciembre, antes de la ampliación. Se repitieron enteros para que todos los casos se midan con el mismo programa. Las conclusiones no cambian.
- `rafaga-plazo-1000ms.jsonl`: comprobación del hallazgo 6.
- `conflictos-primer-diseno.jsonl`: ver «Cambios tras empezar».
- `environment.json`: la máquina.

De dónde sale cada medida:

- Los **intentos** y el **tiempo de un rechazo** salen del registro de cada cliente. El primer intento de una lectura es el trabajo pedido; los demás son lo que añaden reintentos y duplicaciones.
- Las **peticiones en curso**, los **rechazos**, las **lecturas de cada almacén** y las **copias de reparación** salen de `stats`. Las peticiones en curso se consultan cada 50 ms, así que su máximo es una cota inferior del real.
- En **S**, cada lectura vuelve a calcular el hash de lo recibido y lo compara con el pedido.
- En **C**, cada cliente escribe su historia de operaciones. Un comprobador las une y busca violaciones. Tiene su propia prueba, con historias correctas e incorrectas, que no necesita nodos.

**¿Detectan estas pruebas un sistema roto?** Se introdujeron tres defectos, uno cada vez, y las pruebas fallaron con los tres: una búsqueda que ignora las lápidas de una grabación, una subida que no consulta las lápidas y un almacén que admite 12 peticiones en vez de 8.

### Cambios tras empezar

- En C, con el desfase de la tabla de casos, la retirada llegaba casi siempre antes de que la subida consultara las lápidas. En la versión final, una de las retiradas espera a que la subida haya empezado a escribir, que es el momento delicado, y la otra tiene un desfase de hasta 1,5 s.
- U8 exigía todas las réplicas en su sitio. Ahora solo falla si alguna está fuera de sitio **sin** que ningún almacén fuera sospechoso: el diseño sí prevé escribir en otro almacén cuando vence el plazo. Las repeticiones que fallaron con la versión estricta están en los resultados.
- Se añadió el caso **R** al ver, en una ejecución de prueba de la ampliación, que en S32 un rechazo tardaba decenas de milisegundos. Mide un almacén lleno con la máquina en reposo: sus 8 plazas las ocupan escrituras que no avanzan. No tiene predicción previa.

## Resultado observado

3 repeticiones de cada caso (8 de U8), en una máquina virtual de 2 CPU que ejecutaba los nodos y los clientes. Cada celda da los valores de las 3 repeticiones, en orden.

**Carga: la misma pista (L) y pistas distintas (D)**

| Caso | Oyentes que terminan | Cortes | Tiempo hasta sonar, mediana (ms) | Máximo (ms) | Intentos por lectura | Parte del almacén más cargado |
|---|---|---|---|---|---|---|
| L1 | 3/3 | 0 | 84 / 88 / 90 | 84 / 88 / 90 | 1,0 / 1,0 / 1,0 | 27 / 33 / 27 % |
| L8 | 24/24 | 0 | 420 / 514 / 493 | 555 / 559 / 571 | 1,5 / 1,9 / 1,9 | 25 / 28 / 26 % |
| D8 | 24/24 | 0 | 520 / 478 / 515 | 547 / 566 / 559 | 1,9 / 1,8 / 1,9 | 22 / 25 / 22 % |
| L32 | 96/96 | 0 | 1652 / 1746 / 1839 | 1874 / 2213 / 2119 | 2,2 / 1,9 / 2,0 | 24 / 26 / 24 % |
| D32 | 96/96 | 0 | 1979 / 1286 / 1996 | 2291 / 1484 / 2210 | 2,4 / 2,2 / 2,5 | 22 / 23 / 22 % |

Con un reparto perfecto, cada almacén serviría el 20 %. A la vez terminaron todas las subidas (30–33 por repetición) y todas las búsquedas fueron completas, con p95 por debajo de 24 ms.

**Sobrecarga**

| Caso | Lecturas por segundo | Latencia p50 (ms) | p95 (ms) | Intentos por lectura | Rechazos | Lecturas fallidas |
|---|---|---|---|---|---|---|
| S1 | 1572 / 1596 / 1362 | 4,3 / 4,3 / 5,1 | 10,9 / 10,9 / 12,5 | 1,00 / 1,00 / 1,01 | 0 | 0 |
| S8 | 1934 / 2179 / 1711 | 26,7 / 23,6 / 29,8 | 77 / 69 / 88 | 1,21 / 1,21 / 1,21 | 4261 / 4557 / 3950 | 0 |
| S32 | 1552 / 1543 / 1987 | 103 / 118 / 84 | 415 / 420 / 335 | 1,73 / 1,70 / 1,63 | 17 591 / 15 851 / 19 148 | 0 |
| S32K, con un nodo apagado | 1775 / 1367 / 1750 | 86 / 121 / 90 | 381 / 478 / 396 | 1,82 / 1,86 / 1,82 | 18 951 / 14 961 / 18 274 | 1 / 0 / 0 |
| 5 s después de S32, con 1 cliente | 1636 / 1435 / 1617 | 4,2 / 4,7 / 4,1 | 10,4 / 12,0 / 11,0 | 1,00 / 1,01 / 1,01 | — | 0 |
| 5 s después de S32K, con el nodo de vuelta | 1584 / 1189 / 1586 | 4,2 / 5,6 / 4,2 | 11,3 / 15,2 / 10,9 | 1,05 / 1,07 / 1,01 | — | 0 |

- **Datos incorrectos:** 0 en todos los casos.
- **Peticiones en curso en un almacén:** 8 como máximo.
- **El oyente:** terminó sin cortes en las 18 ejecuciones, incluidas las de S8B y S32B.
- **Copias de reparación:** ninguna.
- **La lectura fallida** de S32K, una de 76 881, terminó en `Unavailable`.

**Qué evita el presupuesto de reintentos**

| Caso | Intentos por lectura | Intentos de más, descontando uno por rechazo, sobre lecturas | Lecturas por segundo |
|---|---|---|---|
| S8 | 1,21 / 1,21 / 1,21 | 6 / 7 / 5 % | 1934 / 2179 / 1711 |
| S8B, sin presupuesto | 1,50 / 1,52 / 1,51 | 22 / 23 / 22 % | 1506 / 1372 / 1726 |
| S32 | 1,73 / 1,70 / 1,63 | 2 / 3 / 1 % | 1552 / 1543 / 1987 |
| S32B, sin presupuesto | 3,33 / 3,79 / 3,08 | 57 / 59 / 53 % | 1165 / 917 / 1323 |

**Cuánto tarda un rechazo, visto por el cliente**

| Situación | p50 (ms) | p95 (ms) |
|---|---|---|
| R: almacén lleno, máquina en reposo | 0,26 / 0,33 / 0,27 | 0,40 / 0,48 / 0,41 |
| R: el mismo almacén, sirviendo un objeto de 32 KiB | 0,74 / 0,76 / 0,77 | 1,48 / 1,64 / 1,55 |
| S8 | 19,7 / 17,8 / 23,3 | 52 / 48 / 66 |
| S32 | 61,7 / 67,8 / 53,2 | 148 / 158 / 128 |

**Subidas a la vez (U8)**

| Configuración | Repeticiones | Subidas confirmadas | Objetos sin 3 copias | Repeticiones con réplicas fuera de sitio |
|---|---|---|---|---|
| Por defecto | 8 | 64/64 | 0 | 3 (2, 2 y 1 objetos de 73), con 9, 11 y 7 sospechas por plazo de escritura |
| `DTN_TIMEOUT_MIN_MS=1000` | 5 | 40/40 | 0 | 0, sin ninguna sospecha |

**Conflictos (C)**

| Medida | Resultado (3 repeticiones) |
|---|---|
| Operaciones comprobadas | 25 274 búsquedas, 180 subidas, 48 retiradas, 72 reproducciones |
| Violaciones | 0 |
| Subidas simultáneas a una retirada | 37 confirmadas y 35 con `Conflict` |
| Subidas confirmadas mientras se retiraba su grabación | 25, y ninguna de esas pistas era visible después |
| Objetos con un número de copias incorrecto | 0 |
| Tiempo máximo hasta ver la lápida en los cinco almacenes, desde el final de la ronda | 22 ms |

### Contraste con la predicción

| Medida | ¿Se cumplió? |
|---|---|
| L y D: cortes | Sí: 0 en 243 reproducciones |
| L32: tiempo hasta sonar | **No la mediana** (1,7–1,8 s en vez de menos de 1 s). El máximo sí: 2,2 s |
| D32: parecido a L32 | Sí: entre 0,7 y 1,2 veces |
| Reparto en D32 y en L32 | Sí: como mucho el 23 % y el 26 % |
| Amplificación de S1, S8 y S32 | Sí, aunque S8 supera 1,2 por muy poco |
| S32 sirve al menos el 70 % que S8 | Sí, pero una repetición quedó en el límite: 80 %, 71 % y 116 % |
| Errores en S1, S8 y S32 | Sí: 0 de 234 393 lecturas |
| Un rechazo en S8 tarda menos que servir | Sí: 18–23 ms frente a 24–30 ms de mediana |
| Un rechazo en S32, menos de 50 ms | **No**: 53–68 ms de mediana. El caso R muestra que no los gasta el almacén |
| Intentos de más que no siguen a un rechazo | Sí: entre el 1 % y el 7 % |
| S32K: errores, oyente y lecturas por segundo | Sí: 1 fallo de 76 881, sin cortes, y entre el 88 % y el 114 % de S32 |
| S8B amplifica más que S8 | Sí: 1,5 frente a 1,2 |
| Máximo de 8 en curso, ningún almacén perdido, ninguna copia | Sí |
| Recuperación tras S32 | Sí: p95 entre 0,9 y 1,1 veces el de S1 |
| U8: réplicas en su sitio | **No**: 3 de 8 repeticiones tuvieron alguna fuera |
| C | Sí en todo |

### Hallazgos

1. **Una pista muy pedida no carga siempre a los mismos tres almacenes.** Cada fragmento tiene su propia colocación y el cliente elige la réplica con menos peticiones suyas. Con 32 oyentes de la misma pista, los cinco almacenes sirven lecturas y el más cargado hace el 24–26 % del trabajo, casi como con 32 pistas distintas (22–23 %).
2. **La sobrecarga no se convierte en trabajo sin límite.** Con 6 veces más lecturas en curso que plazas no falla ninguna lectura, y al parar la carga la latencia vuelve a la normal en los primeros 5 s. Lo que crece es la latencia. Con un nodo apagado a la vez, el resultado es parecido.
3. **Los reintentos no se multiplican, pero tampoco son cero.** En S32 hay 1,6–1,7 intentos por lectura. Casi todos los de más siguen a un rechazo: son los reintentos espaciados que `decisions.md` deja fuera del presupuesto, porque sin ellos la lectura fallaría. El resto es del 1–3 % de las lecturas. Sin presupuesto serían 3,1–3,8 intentos por lectura, y se servirían entre un 25 % y un 41 % menos de lecturas.
4. **Un almacén lleno rechaza en 0,3 ms**, menos de la mitad de lo que tarda en servir. Los 53–68 ms de S32 no los gasta en decidir: los almacenes y los 32 clientes comparten 2 CPU, y la respuesta espera su turno.
5. **El presupuesto no acota a muchos clientes que acaban de empezar.** Cada cliente puede gastar 10 intentos de más cada 10 s sea cual sea su tráfico, y al arrancar solo pide unas 15 lecturas. Con 32 oyentes a la vez, los almacenes reciben entre 1,9 y 2,5 intentos por lectura. El total que permite el mínimo crece con el número de clientes.
6. **Al escribir, lo que saca réplicas de su sitio no es la saturación, sino el plazo.** Un almacén saturado se reintenta en su sitio, como se diseñó. Pero con 8 subidas a la vez algunas escrituras superan su plazo (200 ms más el tamaño entre 10 MB/s), el almacén pasa a sospechoso y la réplica va al siguiente. No se pierde nada: siempre hubo 3 copias. El coste es que las lecturas de ese objeto preguntan antes a un almacén que no lo tiene. Con un mínimo de 1 s no ocurrió.
7. **Un cliente sobrecargado sospecha de almacenes sanos, pero eso no pasa de ahí.** En S32 hubo entre 114 y 349 sospechas y ninguna copia de reparación. Separar «sospechoso» (decisión rápida de un cliente) de «perdido» (decisión lenta de los almacenes) evitó mover datos en el peor momento.
8. **Una retirada gana siempre, llegue cuando llegue.** Las 25 subidas confirmadas mientras se retiraba su grabación respondieron que habían terminado bien, y era verdad, pero su pista no se ve. Es lo que permite el contrato.

## Conclusión

Con sobrecarga hay rechazos, pero ningún dato incorrecto, y el sistema se recupera. Los conflictos entre subir y retirar terminaron siempre en un estado que el contrato permite. De los objetivos, no se cumplió siempre el de mantener las réplicas en su sitio, y la causa es el plazo de escritura. Los hallazgos 5 y 6 son la medida de partida para ajustar `DTN_RETRY_BUDGET`, el plazo de escritura (`DTN_MIN_WRITE_MBPS` y `DTN_TIMEOUT_MIN_MS`) y `DTN_HEDGE_MIN_MS`.

## Incertidumbre

- **Una sola máquina de 2 CPU para todo.** Los nodos, los clientes y sus `ffmpeg` compiten por la misma CPU, así que las lecturas por segundo son un límite de esta máquina, no del diseño. Parte de los plazos vencidos y del tiempo hasta sonar de L32 puede venir de ahí. Hay que repetirlo en otra máquina antes de elegir valores.
- **Los clientes comparten proceso.** Cada uno tiene sus conexiones, su detector y su presupuesto, pero no su memoria ni su planificador.
- **Red local.** Entre contenedores de una máquina casi no hay retardo. Con retardo real, los plazos adaptativos partirían de otra latencia.
- **Sobrecarga con un solo nodo apagado.** No se midió con dos, ni con un almacén colgado, ni escribiendo.
- **C comprueba historias, no todos los órdenes posibles.** Que no haya violaciones en 36 rondas no demuestra que no pueda haberlas. El argumento es el diseño (la lápida es monótona); la prueba busca errores de la implementación.
- **Tres repeticiones** bastan para ver el orden de magnitud, no para comparar percentiles con precisión.
