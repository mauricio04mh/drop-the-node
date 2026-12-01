# E1 · Caída de una fuente durante la reproducción

Experimento controlado de la Fase 1. Pone a prueba la garantía central del P10, seguir sonando cuando cae una fuente y queda otra válida, y observa qué hace Ray ante cada tipo de fallo en vez de suponerlo.

Las predicciones de este documento se escribieron **antes** de ejecutar el experimento.

**Escenarios del curso:** F0 (línea base), F1 (crash de un proceso), F2 (crash y restart) y F3 (nodo lento), con la carga W1 (un cliente, una operación cada vez) y W8 (tarea larga: la reproducción dura 60 s y el fallo ocurre en mitad). Los identificadores F0–F6 de este documento son **propios del experimento** y solo F0 coincide con el vocabulario común del curso; la tabla de casos da la correspondencia.

## Escenario

Cinco almacenes (S = 5, N = 3) en una sola máquina, cada uno un actor de Ray en su propio proceso. Un cliente reproduce una pista sin altavoces (`HeadlessOutput` a velocidad real: el mismo reloj de 48 kHz que la tarjeta de sonido). Cuando la reproducción va por el segundo 12, se provoca un fallo en uno o varios almacenes.

| Caso | Fallo | Qué representa | Fallo del «Modelo de fallos» (`decisions.md`) | Escenario del curso |
|---|---|---|---|---|
| F0 | Ninguno | Referencia | — | F0, línea base |
| F1 | `kill -9` del almacén que más segmentos sirve, en el segundo 13: a mitad de camino entre dos peticiones, sin ninguna lectura pendiente | Caída de proceso; Ray lo reinicia | Caída de proceso con recuperación | F2, crash y restart |
| F2 | `kill -9` del almacén preferido de un segmento, 50 ms de audio antes de que se pida | Caída de proceso que la reproducción sí llega a ver | Caída de proceso con recuperación | F2, crash y restart (con una lectura en curso) |
| F3 | Se quita para siempre el almacén que más segmentos sirve (`ray.kill(no_restart=True)`) | Caída sin vuelta | Almacén inaccesible durante toda la reproducción | F1, crash de un proceso |
| F4 | Se congela el almacén que más segmentos sirve (`SIGSTOP`) durante 12 s y luego se reanuda (`SIGCONT`) | Almacén colgado o aislado por la red, y curación | Almacén inaccesible, y lentitud sin límite, que luego se cura | F3, nodo lento (variante: sin respuesta, no solo con retardo) |
| F5 | Se quitan para siempre dos almacenes a la vez | El máximo que se promete tolerar (F = 2) | Dos almacenes inaccesibles a la vez | F1 aplicado a dos procesos a la vez |
| F6 | Se quitan para siempre los tres almacenes que guardan un mismo segmento todavía no pedido | Más allá de lo prometido: el límite | Tres inaccesibles: fuera de lo prometido, para comprobar el límite | Sin equivalente: es el límite propio del sistema |

Quitar un almacén para siempre (F3, F5, F6) es la forma de que no responda durante toda la reproducción. El modelo de fallos lo trata igual que uno inaccesible: «para el cliente, un almacén que no responde es indistinguible de uno caído». La diferencia es que aquí cada petición falla enseguida con un error, en vez de quedarse sin respuesta como en F4. Que el almacén no vuelva no es un fallo del modelo, porque los almacenes se reinician sin límite, y el experimento no depende de ello: termina antes de que nada pudiera volver.

«El almacén que más segmentos sirve» es el primero del orden de colocación para más segmentos de los que faltan por pedir; así el fallo afecta al mayor número de lecturas.

## Carga

Una pista: un tono de 60 s, recodificado a Opus 128 kbit/s en segmentos fMP4 de 2 s. Un solo cliente. Antes de cada repetición se arrancan almacenes nuevos y vacíos y se sube la pista, así que ninguna repetición hereda estado de otra.

**Piloto.** Dos rondas previas, de una repetición por caso (en `E1-piloto/`), mostraron dos defectos del diseño del experimento, no del sistema. Se corrigieron antes de las ejecuciones definitivas, sin cambiar las predicciones:

1. Con una pista de 40 s y 16 s de búfer, la última petición sale en el segundo 24, justo cuando F4 reanuda el almacén: no quedaba nada que pedir y la curación no se podía observar. La pista pasó a 60 s.
2. Los segmentos se piden cuando la reproducción va 16 s antes de su inicio, es decir, en los segundos pares. Matar en el segundo 12 caía a unos 17 ms de una petición, así que F1 era en la práctica igual que F2. F1 pasó a matar en el segundo 13, a mitad de camino entre dos peticiones.

## Afirmaciones bajo prueba

De `decisions.md`, «Qué hace el reproductor cuando una lectura falla»:

- **Corrección:** el audio entregado al decodificador es idéntico byte a byte a la versión guardada al subir, o la reproducción termina con un error. Nunca se salta un segmento.
- **Objetivo:** con como mucho 2 almacenes caídos, la reproducción no tiene cortes, siempre que el retraso de duplicación más el tiempo de lectura de otra réplica sea menor que el audio en el búfer.
- **Límite:** si ninguna réplica de un segmento responde durante `DTN_GIVE_UP_SECONDS`, la reproducción termina con `Unavailable`.

Y sobre Ray, la pregunta de la metodología: ¿qué semántica de fallo **observamos**, y no supusimos?

## Predicción

`decisions.md` predijo antes de programar el reproductor que «matar el almacén que está sirviendo una pista no produce ningún corte». Por caso:

| Caso | Resultado | Cortes | Cambios de fuente | Audio idéntico |
|---|---|---|---|---|
| F0 | `finished` | 0 | 0 | sí |
| F1 | `finished` | 0 | 0 en la mayoría de repeticiones: Ray reinicia el proceso en menos de 0,5 s y las lecturas posteriores no ven la caída. *No es una predicción a ciegas: se observó al probar #11.* | sí |
| F2 | `finished` | 0 | al menos 1 en el segmento elegido; cuesta del orden del retraso de duplicación (decenas de ms), no los 1,4–2 s que tarda Ray en dar el error | sí |
| F3 | `finished` | 0 | 1 por cada segmento restante cuyo preferido es el almacén quitado (motivo `error` el primero, `suspect` los demás) | sí |
| F4 | `finished` | 0 | mientras está congelado, como F3 (motivos `hedged` y `suspect`); tras reanudarlo, la sonda lo readmite en unos 2 s y vuelve a servir segmentos | sí |
| F5 | `finished` | 0 | como F3, con los dos almacenes | sí |
| F6 | `failed` con `Unavailable` (código 4) | 1, que empieza cuando se agota el búfer, unos 16 s de audio después de pedir el segmento perdido | — | no, pero termina con error y no se salta nada |

## Configuración

Todos los parámetros con su valor por defecto (`decisions.md`, «Parámetros»): `DTN_BUFFER_SECONDS=16`, `DTN_PREROLL_SECONDS=4`, `DTN_GIVE_UP_SECONDS=30`, `DTN_SEGMENT_SECONDS=2`, retraso de duplicación adaptativo, plazo de sospecha entre 200 y 2000 ms. Ray 2.58, Python y `ffmpeg` del entorno de pruebas (el script los registra). 5 repeticiones por caso.

Para repetirlo, desde `prototype/`:

```bash
python -m experiments.source_failure --repetitions 5 --out ../docs/experiments/E1-resultados
```

## Disparador del fallo

`prototype/experiments/source_failure.py` sigue la posición de reproducción con `PlaybackSession.status()` y dispara el fallo cuando llega al segundo 12 (en F1, al 13; en F2, cuando llega a 50 ms de audio antes de que se pida el segmento elegido). `kill -9` y `SIGSTOP`/`SIGCONT` se envían al PID del proceso del almacén; quitarlo para siempre es `ray.kill(no_restart=True)`.

## Evidencia recogida

En `E1-resultados/`, una línea JSON por repetición con:

- el resumen de la sesión (resultado, tiempo hasta sonar, cortes, cambios de fuente, segmentos por almacén) y si el audio entregado coincide con el guardado;
- todos los eventos de la sesión, con su tiempo;
- todas las lecturas (`get_traced`): segmento, almacén preferido, almacén que respondió, motivo y latencia;
- el momento del fallo y, en F1 y F2, el PID del almacén antes y después y cuánto tardó en volver a responder.

## Resultado observado

35 ejecuciones (7 casos × 5 repeticiones, intercaladas), todas a velocidad real, el 28 nov 2026, en una máquina de 2 CPU con Python 3.13, Ray 2.58 y `ffmpeg` 6.1.1 (`E1-resultados/environment.json`). La pista tiene 31 segmentos. La tabla sale de `python -m experiments.source_failure --summarize ../docs/experiments/E1-resultados`.

| Caso | Resultado | Cortes | Cambios de fuente al arrancar | Cambios de fuente tras el fallo | Motivos tras el fallo | Audio idéntico |
|---|---|---|---|---|---|---|
| F0 | `finished` 5/5 | 0 | 2–5 | — | — | 5/5 |
| F1 | `finished` 5/5 | 0 | 1–4 | 0 | — | 5/5 |
| F2 | `finished` 5/5 | 0 | 0–3 | 1 | `hedged` | 5/5 |
| F3 | `finished` 5/5 | 0 | 1–5 | 8 | 1 `error`, 7 `suspect` | 5/5 |
| F4 | `finished` 5/5 | 0 | 0–6 | 3 | `hedged` | 5/5 |
| F5 | `finished` 5/5 | 0 | 0–3 | 13 | 2 `error`, 11 `suspect` | 5/5 |
| F6 | `failed` (`Unavailable`) 5/5 | 1, de 14,0 s | 1–3 | 2 | `suspect` | 0/5, con 15 de 31 segmentos entregados y ninguno saltado |

El tiempo hasta empezar a sonar fue de 0,06–0,08 s (mediana por caso). En régimen normal una lectura tarda 2,5 ms de mediana (percentil 95: 3,6 ms; máximo: 9,3 ms; 585 lecturas).

Los almacenes víctima y los segmentos afectados son los mismos en las 5 repeticiones de cada caso: la pista es siempre la misma, así que sus identificadores y su colocación también. Las repeticiones solo varían en los tiempos.

### Contraste con la predicción

| Caso | Predicción | Observado | ¿Se cumplió? |
|---|---|---|---|
| F0 | 0 cambios de fuente | 2–5 al arrancar | **No.** Ver hallazgo 1. |
| F1 | 0 cambios en la mayoría | 0 en las 5. Ray devolvió el almacén con otro proceso en 0,51–0,52 s, y las 7 lecturas que lo preferían después las sirvió él mismo | Sí |
| F2 | ≥ 1 cambio, del orden del retraso de duplicación | 1 cambio (`hedged`), la lectura tardó 7,9–24,6 ms en vez de los 1,4–2 s del error de Ray. Después, el almacén reiniciado sirvió 7 de las 8 lecturas que lo preferían | Sí |
| F3 | 1 por segmento afectado: `error` el primero, `suspect` los demás | 8 cambios: 1 `error` (2,6–3,3 ms) y 7 `suspect`. El almacén quitado no volvió a servir nada | Sí |
| F4 | Como F3 mientras está congelado (`hedged`, `suspect`); vuelve a servir tras reanudarlo | 3 cambios, todos `hedged` (5,4–12,3 ms), **ninguno `suspect`**; tras reanudarlo sirvió las 5 lecturas que lo preferían | En parte: ver hallazgo 2 |
| F5 | Como F3, con dos almacenes | 13 cambios: 2 `error` y 11 `suspect` | Sí |
| F6 | `failed` con `Unavailable`; corte unos 16 s de audio después de pedir el segmento perdido | El segmento 15 se pidió en t = 14,1 s; el corte empezó en t ≈ 30,05 s y la sesión terminó con `Unavailable` en t = 44,1 s, 30 s después de pedirlo. Se reintentó 25 veces con espera exponencial. El segmento 20 tenía las mismas tres réplicas y también se reintentaba (17 veces) | Sí |

### Hallazgos que no se predijeron

1. **La ráfaga del arranque produce duplicados sin que falle nada.** Al empezar se piden de golpe todos los objetos de la ventana (el segmento inicial y 16 s de segmentos). El retraso de duplicación se aprende de latencias medidas en reposo (~2 ms), y esas lecturas simultáneas tardan 7–25 ms, así que el 21 % de las lecturas de los primeros 0,5 s (81 de 385) se duplicaron en otra réplica. Algunas encadenaron más duplicados y llegaron a almacenes que no tienen el objeto: en las 35 ejecuciones, Ray registró 42 respuestas `NotFound` de almacenes que no guardan el objeto pedido. Como todas las subidas se hicieron con los 5 almacenes en marcha, solo pueden ser peticiones duplicadas que pasaron de las 3 réplicas. No afecta a la corrección ni causa cortes, pero carga los almacenes justo al empezar, y con muchos clientes empezando a la vez se notaría. Por eso el evento `source_switch` no significa por sí solo «falló una fuente»: hay que mirar su motivo.
2. **Un almacén colgado nunca llega a ser sospechoso.** Con el almacén congelado, cada lectura que lo prefiere se duplica tras unos 5 ms y la otra réplica responde mucho antes del plazo de sospecha (≥ 200 ms). El detector nunca ve vencer ese plazo, así que el almacén sigue siendo el preferido y cada una de esas lecturas paga el retraso de duplicación. Aquí cuesta milisegundos y nada más, pero significa que el estado del detector no refleja que el almacén está colgado.

### Semántica de fallo de Ray observada

| Fallo | Qué hizo Ray | Qué vio el cliente |
|---|---|---|
| `kill -9` del proceso | Lo reinició con otro proceso en 0,51–0,52 s, con el mismo nombre y sus datos del disco | Nada si no había lectura en curso (F1). Si la había, la petición duplicada la resolvió en milisegundos (F2) |
| `ray.kill(no_restart=True)` | Marcó el actor como muerto: las llamadas fallan enseguida. La primera lectura afectada, contando el cambio a otra réplica, tardó 2,3–4,8 ms | Un `error` y después `suspect` |
| `SIGSTOP` | Nada: no detecta un proceso colgado; las llamadas quedan esperando | Solo las peticiones duplicadas lo evitan. Lo descubre nuestro código, no Ray |

### Segunda ejecución, en otra máquina

`E1-resultados-segunda-maquina/` contiene el mismo experimento ejecutado después en una máquina de 12 CPU, con Python 3.12, Ray 2.58 y `ffmpeg` 6.1.1, con 2 repeticiones por caso (14 ejecuciones). Los resultados son los mismos: 0 cortes en todos los casos con hasta 2 almacenes caídos, audio idéntico en todos los `finished`, y F6 termina con `Unavailable` (el corte empieza en t = 30,0 s, la sesión termina en t = 44,1 s con 15 de 31 segmentos entregados). Los cambios de fuente tras el fallo coinciden con la tabla (F2: 1; F3: 8; F4: 3; F5: 13), y Ray devolvió el almacén en 0,52 s en F1 y F2.

La única diferencia es la ráfaga del arranque: en F0 no hubo ningún cambio de fuente al arrancar (en la primera máquina, 2–5). Con 12 CPU las lecturas simultáneas del inicio compiten menos y no superan el retraso de duplicación, lo que es coherente con la explicación del hallazgo 1.

## Conclusión

- **La corrección se cumplió en las 35 ejecuciones.** Siempre que terminó con `finished`, el audio entregado fue idéntico byte a byte al guardado. Cuando no se pudo (F6), la sesión terminó con `Unavailable` sin saltar ni entregar ningún segmento incorrecto.
- **El objetivo se cumplió.** Con hasta 2 almacenes caídos, colgados o reiniciados, hubo **0 cortes en las 25 ejecuciones con fallo** (y en las 5 sin fallo). Cambiar de fuente costó entre 2 y 25 ms, frente a 16 s de búfer, así que la condición «retraso de duplicación + lectura de otra réplica < audio en el búfer» se cumple con un margen de tres órdenes de magnitud.
- **El límite se comportó como está declarado.** Con las 3 réplicas de un segmento perdidas, la reproducción sigue mientras dura el búfer, se corta y termina con `Unavailable` a los `DTN_GIVE_UP_SECONDS`.
- **Lo que la Fase 2 tiene que reconstruir.** Lo que da la tolerancia a fallos es código nuestro: el detector y las peticiones duplicadas. Ray aporta el reinicio automático, que esconde las caídas breves, y no detecta los procesos colgados. En la versión nativa, el reinicio es tarea del supervisor de procesos, y la detección de cuelgues tiene que seguir siendo nuestra.
- **Para ajustar en el diseño.** Hace falta un mínimo para el retraso de duplicación, o tener en cuenta las peticiones en curso, para que la ráfaga del arranque no duplique lecturas sin motivo (hallazgo 1). Y conviene decidir si un almacén que siempre pierde contra su duplicado debe pasar a sospechoso (hallazgo 2).

## Incertidumbre restante

Para cada límite: qué no se hizo, por qué se aceptó y dónde se cubre o cuándo se resolverá.

- **Una sola máquina.** Todos los almacenes comparten CPU y disco, y las latencias son de memoria compartida (~2,5 ms). Se hizo así porque el prototipo corre sobre un único nodo de Ray, y repartir los almacenes en varios nodos es una cuestión abierta del diseño. Con red real, el retraso de duplicación y el tiempo de cambio serían mayores. El margen frente a 16 s de búfer es de tres órdenes de magnitud, así que no se espera que cambie el resultado, pero no se ha medido. Las latencias de red reales entran en la campaña de la Fase 3.
- **`SIGSTOP` imita un cuelgue, no una partición de red completa.** Es la forma de dejar vivo un almacén que no responde en una sola máquina, y para el cliente es indistinguible de uno aislado por la red (el modelo de fallos los trata igual). El proceso congelado tampoco atiende a Ray, que aquí no lo detectó en 12 s. No se probó qué hace Ray con un proceso colgado durante mucho más tiempo porque cada ejecución dura 60 s y el cuelgue dura 12, ni una partición real entre máquinas porque exige varios nodos. La partición con su reparación es un escenario de la campaña de la Fase 3.
- **Un solo cliente y una sola pista.** E1 aísla el efecto de cada fallo en un cliente para poder atribuírselo sin ruido. Como la pista es siempre la misma, sus identificadores y su colocación también lo son: cada caso afecta siempre a los mismos segmentos y almacenes, y las repeticiones solo varían en los tiempos, que es lo que se quiere. El efecto acumulado de varios clientes, en particular de las ráfagas del arranque (hallazgo 1), se midió después en otro experimento con 1, 4 y 8 clientes a la vez, donde la ráfaga crece pero no afecta al audio.
- **Sin altavoces.** Se usó el reloj monótono (`HeadlessOutput`) para que las ejecuciones se puedan repetir en cualquier máquina sin nadie escuchando. El código que detecta cortes es el mismo con la tarjeta de sonido; lo único distinto es el reloj, y el de una tarjeta real puede derivar respecto al monótono. No se probó automáticamente porque exige hardware de audio; el panel reproduce por la tarjeta y permite comprobarlo a mano.
- **Sin reparación activa.** El agente de reparación espera 60 s antes de dar un almacén por perdido y cada ejecución dura 60 s, así que no habría repuesto nada durante la reproducción aunque estuviera en marcha; por eso F3 y F5 no muestran la reposición de réplicas. La reposición tiene pruebas de extremo a extremo con almacenes reales, y medir cuánto tarda en recuperarse la redundancia es un experimento distinto, de minutos, que corresponde a la campaña de la Fase 3.
