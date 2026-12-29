# Informe · Parte 2 · Una operación de principio a fin y dos fallos a la vez

Esta parte sigue una operación real por todos los procesos que toca y explica qué pasa cuando fallan dos componentes a la vez. Todo sale de ejecuciones sobre el clúster de cinco nodos de `native/deploy/cluster.sh`. La arquitectura, los componentes y las decisiones están en la parte 1 (`1-servicio-y-arquitectura.md`) y en `docs/decisions.md`.

Las predicciones de este documento se escribieron **antes** de ejecutar los experimentos.

## 1. Cómo se sigue una operación

`docs/decisions.md`, «Cómo se observa el sistema», fija el mecanismo:

- El cliente `dtn` crea un **`op_id`** por operación lógica (una subida, una búsqueda, una reproducción) y lo envía en los metadatos de cada petición. Cada almacén registra el mismo `op_id` en cada línea que escribe por esa petición.
- Cada línea de registro es un objeto JSON con `node`, `incarnation`, `op_id`, `attempt`, `event` y la hora. `incarnation` cambia cada vez que el supervisor relanza un almacén; `attempt` dice a qué petición del cliente pertenece cada línea de un almacén.
- El cliente escribe en `DTN_LOG_FILE` (por defecto `logs/dtn.log`); los almacenes, en la salida de su contenedor.
- `cluster.sh trace OP_ID` reúne los registros de los cinco nodos y del cliente, se queda con las líneas de ese `op_id` y las ordena por la hora de cada proceso (`dtn-admin trace`).

El orden entre nodos vale lo que valgan sus relojes. Aquí los cinco contenedores comparten el reloj de la misma máquina, así que el orden es fiable; en máquinas distintas solo `attempt` relaciona con seguridad una línea del almacén con la petición del cliente.

## 2. Una subida, salto a salto

Experimento E6.1 (registro en la sección 5).

## 3. Dos fallos a la vez

### 3.1 Todos los pares (tarea 17, E3)

La tabla completa, con la configuración y las predicciones, está en `docs/experiments/E3-pares-de-fallos.md`. Resumen: 15 pares de los cinco fallos (`crash`, `kill`, `freeze`, `lose-disk` y aislar un nodo con `partition`), provocados en los dos almacenes que guardan un mismo segmento todavía no pedido, mientras un cliente reproduce, otro sube y otro busca. En los 15, 0 cortes en las dos reproducciones, ninguna subida ni búsqueda falló y se recuperaron las 3 copias de todo en 0,3–12,6 s, con plazos cortos (`DTN_STORE_LOST_SECONDS` = 5).

### 3.2 Un par trazado, con los plazos por defecto

Experimento E6.2 (registro en la sección 5).

## 4. Límites

### 4.1 Una partición que deja al cliente con dos almacenes

Experimento E6.3 (registro en la sección 5).

## 5. Registros de experimento

Común a los tres:

- **Clúster:** cinco nodos (S = 5, N = 3), cada uno en su contenedor, levantados con `native/deploy/cluster.sh up` sobre el commit `ed0c596` (`feat/fault-pairs`). El cliente es esta misma máquina (10.77.0.1).
- **Configuración:** los plazos por defecto de `docs/decisions.md` («Tabla de parámetros»), salvo `DTN_MIN_WRITE_MBPS` = **2,5**, el valor que fija la tarea 19 para la versión nativa (en `ed0c596` el valor por defecto todavía es 10; se pasa a los nodos y al cliente como variable de entorno). Con los plazos por defecto: `DTN_STORE_LOST_SECONDS` = 60, `DTN_REPAIR_INTERVAL_SECONDS` = 30, `DTN_PROBE_INTERVAL_SECONDS` = 5, `DTN_SEARCH_TIMEOUT_MS` = 2000, `DTN_GIVE_UP_SECONDS` = 30 y `DTN_GC_GRACE_SECONDS` = 86 400.
- **Audio:** tonos generados con `ffmpeg`, con licencia propia. Segmentos de 2 s.

### E6.1 · Una subida, trazada

| Campo | Valor |
|---|---|
| Escenario | Clúster sano, vacío. |
| Carga | Una sola orden: `dtn --json upload` de un tono de 20 s. |
| Afirmación bajo prueba | Una subida consulta las lápidas en todos los almacenes, escribe cada objeto en los N = 3 primeros almacenes de su orden de colocación y escribe el manifiesto al final, y todo eso se puede seguir con un único `op_id` (`decisions.md`, «Cómo se sube una pista» y «Cómo se observa el sistema»). |
| Configuración | La común. |
| Disparador del fallo | Ninguno. |

**Predicción.**

1. La traza empieza y termina en el cliente, y entre medias aparecen los cinco almacenes con el mismo `op_id`.
2. Primero, la consulta de lápidas llega a los cinco almacenes y responden todos.
3. Después, cada objeto (el original, el segmento de inicio y unos 10 segmentos de audio) se escribe en exactamente 3 almacenes, los 3 primeros de su orden de colocación, y ningún objeto se escribe dos veces en el mismo almacén.
4. El manifiesto se escribe el último, también en 3 almacenes, después de que se confirmen todas las demás escrituras.
5. Sin reintentos (`attempt` = 1 en todas las peticiones) y en menos de 2 s, sin contar la recodificación.

### E6.2 · `kill` + `freeze` durante una reproducción, trazado

| Campo | Valor |
|---|---|
| Escenario | Clúster sano con dos pistas de 60 s ya subidas. |
| Carga | Un cliente reproduce la pista A (`dtn --json play --headless`). Con los dos fallos ya provocados, otro cliente empieza a reproducir la pista B. |
| Afirmación bajo prueba | Con dos almacenes fuera a la vez, uno apagado y otro colgado, el cliente sigue sonando sin cortes y el sistema vuelve solo a tener 3 copias de todo; la traza de la reproducción muestra dónde se cambió de fuente y por qué. Con los plazos por defecto, la recuperación la marca `DTN_STORE_LOST_SECONDS`. |
| Configuración | La común (plazos por defecto). |
| Disparador del fallo | A los ~5 s de reproducción: `cluster.sh kill` en el primer almacén del orden de colocación de un segmento de A todavía no pedido (el que empieza en el segundo 30), y `cluster.sh freeze` en el segundo. Queda una sola copia accesible de ese segmento. A los 150 s del primer fallo se deshacen los dos (`start` y `resume`). |

**Predicción.**

| Afirmación | Predicción |
|---|---|
| Cortes | 0 en las dos reproducciones: hay 16 s de audio por delante y la tercera réplica responde enseguida. |
| Traza del segmento elegido | Lo entrega el tercer almacén de su orden. La traza muestra el porqué: el apagado responde con error al instante (`error`) o ya era sospechoso (`suspect`); el colgado no responde y el cliente pasa a la siguiente réplica al vencer el retraso de duplicación o el plazo de sospecha (`hedged` o `suspect`). Ese segmento llega en menos de 2 s. |
| Segunda reproducción | Empieza en 1,5–2,5 s, frente a ~0,1 s sin fallos, porque la consulta de lápidas espera `DTN_SEARCH_TIMEOUT_MS` = 2 s al almacén colgado. Con 3 almacenes respondiendo, la consulta es concluyente: `withdrawal_checked = true`. |
| 3 copias de todo en los almacenes accesibles | Entre 60 y 100 s después del primer fallo: hay que esperar a darlos por perdidos (60 s) y a la siguiente ronda de reparación (cada 30 s), más el tiempo de copiar unos 70 objetos. |
| Tras deshacer los fallos | Los cinco responden y ningún objeto tiene menos de 3 copias. Quedan copias de más, que no se recortan hasta `DTN_GC_GRACE_SECONDS` (un día). |

### E6.3 · Partición que deja al cliente con dos almacenes

| Campo | Valor |
|---|---|
| Escenario | Las dos pistas de E6.2 y la subida de E6.1, con los cinco almacenes sanos y con 3 copias de todo. |
| Carga | Durante la partición, desde el lado del cliente, una orden detrás de otra: `upload` de una pista nueva, `search`, `list` y `play` de cada pista ya subida. |
| Afirmación bajo prueba | En el lado con menos de N almacenes no se confirma ninguna escritura; las lecturas siguen con lo que hay a mano y lo dicen (`complete = false`, `withdrawal_checked = false`), y lo que no está a mano termina en `Unavailable`, nunca en datos incorrectos (`decisions.md`, «Qué pasa durante una partición»). |
| Configuración | La común. |
| Disparador del fallo | `cluster.sh partition client,A,B C,D,E`, con A y B dos almacenes cualesquiera; se deshace con `cluster.sh heal`. |

**Predicción.**

| Orden | Predicción |
|---|---|
| `upload` | `Unavailable` (código 4) en unos 2 s, sin escribir nada: no puede descartar las lápidas con solo 2 almacenes. La traza muestra la consulta de lápidas y ninguna escritura. |
| `search` y `list` | Responden en unos 2 s con lo que tengan A y B y `complete = false`. Como cada manifiesto tiene 3 copias entre 5 almacenes, cada pista tiene un 90 % de probabilidad de tener alguna a este lado. |
| `play` | Una pista suena entera, con `withdrawal_checked = false`, si todos sus objetos tienen alguna copia en A o B. Si no, suena hasta el primer segmento que solo está al otro lado, se corta y termina con `Unavailable` a los `DTN_GIVE_UP_SECONDS` = 30 s del corte. Con unos 30 segmentos por pista, lo esperable es que una pista de 60 s **no** suene entera. Nunca se entregan datos distintos de los subidos. |
| Tras `heal` | Las mismas órdenes vuelven a funcionar con normalidad: `upload` se confirma y `search` responde con `complete = true`. |

### E6.3b · La misma partición, con el clúster limpio

*Predicción añadida después de ver el resultado de E6.3 y antes de ejecutar E6.3b.* En E6.3, la reparación de E6.2 había dejado en `store-1` copias de más de todo, así que no se podía ver la rama que termina en `Unavailable`. E6.3b repite E6.3 tras `cluster.sh wipe`, con las mismas tres pistas recién subidas (los mismos `track_id`) y sin ningún fallo antes, de modo que cada objeto tiene solo sus 3 copias en los 3 primeros almacenes de su orden.

| Campo | Valor |
|---|---|
| Escenario | Clúster vacío; se suben las pistas de 440 Hz (20 s), 523 Hz (60 s) y 659 Hz (60 s). |
| Carga | La de E6.3. |
| Afirmación bajo prueba | La de E6.3. |
| Configuración | La común. |
| Disparador del fallo | `cluster.sh partition client,store-1,store-2 store-3,store-4,store-5`; se deshace con `cluster.sh heal`. |

**Predicción**, calculada con el orden de colocación (`E6-resultados/orden.py`) de cada objeto:

| Pista | Objetos sin copia en `store-1` ni `store-2` | Predicción |
|---|---|---|
| 440 Hz | El manifiesto y el segmento 5 | No aparece en `search` ni en `list`. `play` no suena nada y termina con `Unavailable` (código 4) en 30 s como mucho. |
| 523 Hz | Ninguno | Suena entera, sin cortes, con `withdrawal_checked = false`. |
| 659 Hz | Los segmentos 6, 7, 18, 22 y 30 | Suena hasta el segundo 12, se corta (el segmento 6 no llega) y termina con `Unavailable` (código 4) unos 30 s después de pedir ese segmento, que se pide al empezar porque cae en los 16 s de búfer. Nunca suena un segmento equivocado. |

`upload` termina con `Unavailable` como en E6.3; `search` y `list` responden en unos 2 s con `complete = false` y solo las pistas de 523 y 659 Hz.
