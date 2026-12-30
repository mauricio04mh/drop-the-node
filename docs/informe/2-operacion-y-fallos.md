# Informe · Parte 2 · Una operación de principio a fin y dos fallos a la vez

Esta parte sigue una operación real por todos los procesos que toca y explica qué pasa cuando fallan dos componentes a la vez. Todo sale de ejecuciones sobre el clúster de cinco nodos de `native/deploy/cluster.sh`. La arquitectura, los componentes y las decisiones están en la [parte 1](1-servicio-y-arquitectura.md) y en `docs/decisions.md`.

Las predicciones de los experimentos (sección 5) se escribieron **antes** de ejecutarlos y están, tal cual, en un commit anterior al de los resultados. La de E6.3b se añadió después de ver E6.3 y antes de ejecutar E6.3b.

## 1. Cómo se sigue una operación

`docs/decisions.md`, «Cómo se observa el sistema», fija el mecanismo:

- El cliente `dtn` crea un **`op_id`** por operación lógica (una subida, una búsqueda, una reproducción) y lo envía en los metadatos de cada petición. Cada almacén escribe el mismo `op_id` en cada línea que registra por esa petición.
- Cada línea de registro es un objeto JSON con `node`, `incarnation`, `op_id`, `attempt`, `event` y la hora. `incarnation` cambia cada vez que se relanza un almacén. `attempt` numera las peticiones de la misma operación sobre el mismo objeto, y es lo que relaciona con seguridad una línea del almacén con la petición del cliente.
- El cliente escribe en `DTN_LOG_FILE` (por defecto `logs/dtn.log`) y en su historia, `DTN_HISTORY_FILE` (por defecto `logs/history.jsonl`): una línea al invocar cada operación y otra al terminar, con su `op_id`. Los almacenes escriben en la salida de su contenedor.
- `cluster.sh trace OP_ID` reúne los registros de los cinco nodos y del cliente, se queda con las líneas de ese `op_id` y las ordena por la hora de cada proceso (`dtn-admin trace`). Cada fila dice cuántos milisegundos pasaron desde la primera (`MS`), qué proceso la escribió (`store-3#1` es `store-3` en su primera encarnación), el evento, el intento y el resto de los campos.

Antes de la operación, cada orden saluda a los cinco almacenes (`handshake`) con un `op_id` propio, que se ve en `DTN_LOG_FILE` pero no en la traza de la operación. Si algún almacén no contesta, el saludo espera 200 ms (`DTN_TIMEOUT_MIN_MS`) desde la primera respuesta y sigue sin él (`native/internal/cluster/cluster.go`, `handshake`).

El `op_id` se saca de la historia del cliente, de los eventos de `dtn --json play` o del JSON de un error. Una orden que termina bien no lo imprime: su salida es solo el resultado.

El orden entre nodos vale lo que valgan sus relojes. Aquí los cinco contenedores comparten el reloj de la misma máquina y el orden es fiable. En máquinas distintas, solo `attempt` relaciona con seguridad cada línea del almacén con su petición.

### Cómo repetir las trazas

Todas las trazas de este documento salen de `docs/experiments/E6-trazas.sh`, que deja los registros, las trazas y un resumen de cada paso en `docs/experiments/E6-resultados/`. Los pasos se ejecutan en este orden: `e61` vacía el clúster, lo levanta y traza una subida; `e62` provoca `kill` + `freeze` durante una reproducción (unos 4 minutos); `e63` parte la red después de `e62`; y `e63b` vacía el clúster, vuelve a subir las pistas y parte la red igual. Desde la raíz del repo, con Docker (no Docker Desktop: las pruebas usan las IP de los contenedores), Go, ffmpeg, jq y python3:

```bash
docs/experiments/E6-trazas.sh e61
docs/experiments/E6-trazas.sh e62
docs/experiments/E6-trazas.sh e63
docs/experiments/E6-trazas.sh e63b
```

Cada ejecución da `op_id` nuevos, que el guion saca de la historia del cliente y escribe en `E6-resultados/eNN.txt`. Se repitieron los cuatro pasos enteros, desde cero, el mismo día (resúmenes en `E6-resultados/repeticion/`). Salió lo mismo: los mismos `track_id`, el mismo segmento elegido y los mismos almacenes en cada fallo, 0 cortes, las 3 copias a los 70,9 s (69,2 s la primera vez) y la pista de 659 Hz cortada a los 13,9 s y terminada con `Unavailable` a los 31,8 s. Solo cambian los `op_id` y los tiempos, en décimas de segundo. A mano, la traza de una subida es:

```bash
cd native
export DTN_MIN_WRITE_MBPS=2.5
deploy/cluster.sh up
go build -o /tmp/dtn-bin/ ./cmd/dtn && export PATH=/tmp/dtn-bin:$PATH
eval "$(deploy/cluster.sh env uploader)"
ffmpeg -y -f lavfi -i sine=frequency=440:duration=20 -c:a flac /tmp/tono.flac
dtn --json upload /tmp/tono.flac --title "Tono 440" --artist drop-the-node --license CC0-1.0
deploy/cluster.sh trace "$(jq -r 'select(.event == "invoke") | .op_id' logs/history.jsonl | tail -1)"
```

`cluster.sh trace` lee los registros de los contenedores, así que solo funciona mientras existen: `cluster.sh down` los borra.

## 2. Una subida, salto a salto (E6.1)

Subida de un tono de 20 s al clúster sano y vacío, con `op_id` `e8b27fdd1ea6c032`. La traza completa tiene 143 líneas (`E6-resultados/e61-traza.txt`); estos son sus pasos.

| MS | Dónde | Qué pasa |
|---|---|---|
| 0 | Cliente | Empieza la operación `upload`. Todo lo que sigue hasta los 360 ms es local: validar los metadatos, copiar el archivo a una carpeta privada, recodificarlo con ffmpeg en segmentos de 2 s y calcular el identificador SHA-256 de cada objeto. El identificador de la pista es el del manifiesto, así que se conoce antes de escribir nada. |
| 359,9–362,3 | Cliente → los 5 almacenes | **Consulta de lápidas**, en paralelo. Cada almacén comprueba el certificado del cliente (`caller=uploader/uploader`: TLS mutuo y papel `uploader`) y responde en 1,1 ms como mucho. El cliente tiene las 5 respuestas a los 3,2 ms de enviar la consulta. Con 3 bastaría para que la consulta fuera concluyente (S − N + 1). Ninguna lápida: se puede escribir. |
| 366,0–421,0 | Cliente → 3 almacenes por objeto | **Escrituras.** 13 objetos (el original, el segmento de inicio y 11 segmentos de audio: 10 de 2 s y uno de 20 ms), cada uno en los 3 primeros almacenes de su orden de colocación, hasta 8 a la vez (`DTN_UPLOAD_PARALLELISM`). El plazo de cada escritura sale de su tamaño y de `DTN_MIN_WRITE_MBPS` = 2,5. Cada una tarda entre 0,7 y 24 ms en el almacén, y entre 2,4 y 48 ms vista desde el cliente. |
| 418,6 | Cliente → `store-3`, `store-4`, `store-5` | **El manifiesto, el último**, 2,3 ms después de la última confirmación de los demás objetos. Desde este momento la pista es visible y está confirmada con 3 réplicas. |
| 421,6 | Cliente | Termina la operación con `result=ok` y el cliente imprime el `track_id`. |

Dónde fue cada objeto (salida de `E6-resultados/comprobar_subida.py`, que calcula el orden de colocación igual que `native/internal/placement`):

| Objeto | Qué es | Almacenes | ¿Los 3 primeros de su orden? |
|---|---|---|---|
| `4f863b5fb0…` | Original | store-1, store-2, store-4 | Sí |
| `f0cb37645c…` | Segmento de inicio | store-1, store-4, store-5 | Sí |
| `f1d093b42c…` | Segmento 0 | store-1, store-2, store-4 | Sí |
| `9e77cc133a…` | Segmento 1 | store-1, store-3, store-4 | Sí |
| `baa1f617d9…` | Segmento 2 | store-1, store-2, store-5 | Sí |
| `678051d74b…` | Segmento 3 | store-1, store-2, store-3 | Sí |
| `6e80c8ee6d…` | Segmento 4 | store-1, store-2, store-5 | Sí |
| `e955ffa5f1…` | Segmento 5 | store-3, store-4, store-5 | Sí |
| `3e9e88f605…` | Segmento 6 | store-1, store-4, store-5 | Sí |
| `f7bfe7114a…` | Segmento 7 | store-1, store-3, store-5 | Sí |
| `17d509b1f7…` | Segmento 8 | store-1, store-3, store-5 | Sí |
| `3fac0c6c5a…` | Segmento 9 | store-2, store-3, store-5 | Sí |
| `197ffcfc14…` | Segmento 10 (20 ms) | store-1, store-4, store-5 | Sí |
| `49b38fc8a7…` | Manifiesto (`track_id`) | store-3, store-4, store-5 | Sí |

Lo que enseña la traza:

- **Un único `op_id` atraviesa los seis procesos.** El cliente registra cada intento con el almacén y el resultado; el almacén, la petición y la respuesta con el objeto y quién llamó. Se emparejan por `op_id`, almacén y `attempt`.
- **Todas las peticiones son el primer intento** (`attempt` = 1) y todos los almacenes están en su primera encarnación (`#1`): sin fallos no hay reintentos ni duplicaciones.
- **El coste está en el cliente:** 360 ms de recodificar frente a 61 ms de red. La subida no pasa por ningún intermediario: el cliente calcula la colocación y escribe directamente en cada almacén, y en la traza no aparece ninguna petición entre almacenes.
- **El orden de las fases es el que fija `decisions.md`:** nada se escribe antes de descartar las lápidas, y el manifiesto, que es lo que hace visible la pista, va después de que todo lo demás tenga sus 3 copias.

## 3. Dos fallos a la vez

### 3.1 Todos los pares (tarea 17, E3)

Experimento de la tarea 17 (`docs/experiments/E3-pares-de-fallos.md`, datos en `E3-resultados/pairs.jsonl`). Se combinan de dos en dos cinco fallos: `crash` (muere el proceso del almacén y su supervisor lo relanza), `kill` (se apaga el nodo), `freeze` (el almacén se cuelga), `lose-disk` (el nodo vuelve con el disco vacío) e `isolate` (`partition` deja al nodo solo). Cada par se provoca en los dos almacenes que guardan un mismo segmento todavía no pedido, mientras un cliente reproduce una pista de 60 s, otro sube pistas y otro busca; con los fallos ya provocados empieza una segunda reproducción. Plazos cortos: `DTN_STORE_LOST_SECONDS` = 5, `DTN_REPAIR_INTERVAL_SECONDS` = 3, `DTN_PROBE_INTERVAL_SECONDS` = 1. Se repite con `make pairs` desde `native/`.

| Par | Cortes (1.ª, 2.ª reproducción) | Subidas (la más lenta) | Búsquedas (la más lenta) | Fallos de los clientes | 3 copias de todo, tras el fallo | Todo en su sitio, tras deshacerlo |
|---|---|---|---|---|---|---|
| Control, sin fallos | 0, 0 | 79 (0,3 s) | 190 (0,1 s) | 0 | — | — |
| `crash` + `crash` | 0, 0 | 80 (0,3 s) | 191 (0,1 s) | 0 | 0,3 s | 0,1 s |
| `crash` + `kill` | 0, 0 | 31 (2,1 s) | 42 (2,0 s) | 0 | 10,4 s | 1,0 s |
| `crash` + `freeze` | 0, 0 | 28 (2,1 s) | 37 (2,0 s) | 0 | 12,6 s | 0,2 s |
| `crash` + `lose-disk` | 0, 0 | 78 (0,4 s) | 188 (1,0 s) | 0 | 2,0 s | 0,1 s |
| `crash` + `isolate` | 0, 0 | 28 (2,5 s) | 40 (2,0 s) | 0 | 10,2 s | 0,5 s |
| `kill` + `kill` | 0, 0 | 29 (2,1 s) | 38 (2,0 s) | 0 | 9,2 s | 0,8 s |
| `kill` + `freeze` | 0, 0 | 28 (2,0 s) | 36 (2,2 s) | 0 | 11,9 s | 0,8 s |
| `kill` + `lose-disk` | 0, 0 | 30 (2,0 s) | 40 (2,0 s) | 0 | 9,1 s | 1,1 s |
| `kill` + `isolate` | 0, 0 | 28 (2,5 s) | 37 (2,0 s) | 0 | 9,7 s | 1,3 s |
| `freeze` + `freeze` | 0, 0 | 28 (2,1 s) | 36 (2,2 s) | 0 | 12,6 s | 1,0 s |
| `freeze` + `lose-disk` | 0, 0 | 29 (2,0 s) | 37 (2,0 s) | 0 | 11,5 s | 0,8 s |
| `freeze` + `isolate` | 0, 0 | 28 (2,4 s) | 37 (2,0 s) | 0 | 11,4 s | 1,5 s |
| `lose-disk` + `lose-disk` | 0, 0 | 78 (1,1 s) | 189 (1,0 s) | 0 | 1,8 s | 0,2 s |
| `lose-disk` + `isolate` | 0, 0 | 28 (2,1 s) | 37 (2,0 s) | 0 | 10,1 s | 0,0 s |
| `isolate` + `isolate` | 0, 0 | 28 (2,5 s) | 38 (2,2 s) | 0 | 9,7 s | 0,0 s |

En los 15 pares no hubo ningún corte, ninguna subida ni búsqueda falló y las 3 copias volvieron solas. El coste es la lentitud: mientras un almacén no contesta, cada orden `dtn` tarda unos 2 s. Para comprobar que la prueba detecta un fallo real, se repitió `kill` + `kill` apagando también el tercer almacén del segmento: la prueba falló, como debía.

### 3.2 Un par trazado, con los plazos por defecto (E6.2)

Se elige `kill` + `freeze` porque junta los dos fallos que no responden, y se ejecuta con los **plazos por defecto** (`DTN_STORE_LOST_SECONDS` = 60, `DTN_REPAIR_INTERVAL_SECONDS` = 30), que E3 no midió. El cliente reproduce la pista A (`fe84bef5bb…`, 60 s, 31 segmentos). El segmento 15 (del segundo 30 al 32) tiene el orden `store-4`, `store-2`, `store-5`, `store-1`, `store-3`: se apaga `store-4` y se cuelga `store-2`, y de ese segmento queda una sola copia accesible, la de `store-5`.

Traza de la reproducción A (`op_id` `c79772c3d7f3c92d`, `E6-resultados/e62-traza-a.txt`). `t` es el tiempo desde que empezó la operación, según la traza (`MS`).

| t | Qué pasa |
|---|---|
| 0,08 s | Empieza a sonar (`time_to_start` = 0,076 s). La consulta de lápidas tuvo las 5 respuestas: `withdrawal_checked = true`. |
| 5,1 s | `cluster.sh kill store-4` y, 0,1 s después, `cluster.sh freeze store-2` (`E6-resultados/faults.jsonl`). |
| 8,08 s | **Primer encuentro con el nodo apagado.** El segmento 12 prefiere `store-4`. El intento 1 va allí y no vuelve: el contenedor ya no existe y los paquetes a su IP se pierden sin que nadie conteste. A los 20 ms (`DTN_HEDGE_MIN_MS`) sale el intento 2, **duplicado**, a `store-3`, que lo sirve en 0,4 ms. Evento `source_switch` con `reason=hedged`. |
| 8,28 s | A los 200 ms (`DTN_TIMEOUT_MIN_MS`) el intento 1 se abandona (`result=cancelled`) y el cliente marca `store-4` como **sospechoso** (`suspect`, `reason=timeout`). |
| 14,08 s | **El segmento elegido.** `store-4` es sospechoso y se salta. El intento 1 va a `store-2`, colgado. A los 20 ms, el intento 2 va a `store-5`, que lo sirve en 0,7 ms: el segmento llega con 22,5 ms de espera. Evento `source_switch` con `preferred=store-4`, `reason=suspect`. |
| 14,28 s | A los 200 ms se abandona el intento a `store-2` y queda también sospechoso. |
| 18–44 s | Cada segmento que preferiría `store-2` o `store-4` va directamente a otra réplica, sin esperar: 8 cambios de fuente más, todos con `reason=suspect`. |
| 60,08 s | Termina: 31 de 31 segmentos, **0 cortes**, 10 cambios de fuente. |

Las líneas del segmento 15 en la traza (sin el campo `pid` ni el `peer` de la respuesta, para que quepan):

```
14097.2  store-5#1  request   2  call=get caller=listener/listener id=e0f6ca22d2… peer=10.77.0.1:58430 priority=foreground
14097.9  store-5#1  response  2  call=get caller=listener/listener id=e0f6ca22d2… ms=0.716 priority=foreground result=ok
14098.6  client#    attempt   2  call=get ms=2.011 result=ok store=store-5
14098.8  client#    play event   data={"preferred":"store-4","reason":"suspect","store":"store-5"} kind=source_switch segment=15
14098.8  client#    play event   data={"store":"store-5","wait_ms":22.5} kind=segment_received segment=15
14277.1  client#    suspect      reason=timeout store=store-2
14277.5  client#    attempt   1  call=get ms=201.206 result=cancelled store=store-2
```

El intento 1 a `store-2` no aparece del lado del almacén: un almacén colgado no registra nada. Solo lo ve el cliente, cuando lo abandona.

**Segunda reproducción** (pista B, `op_id` `8bd06461b821622f`), empezada con los dos fallos ya provocados. El manifiesto llega de `store-3` en 2,3 ms y `store-1`, `store-3` y `store-5` responden a la consulta de lápidas en menos de 8 ms, pero el cliente espera a los otros dos: a los 1,79 s, `store-4` y `store-2` terminan con `Unavailable`. Ese tiempo no lo pone la consulta, cuyo plazo (`DTN_SEARCH_TIMEOUT_MS`) acabaría a los 2,0 s, sino la conexión: el cliente abre la conexión con cada almacén al arrancar la orden, 0,21 s antes de la operación, y gRPC abandona un intento de conexión a los 2 s (`MinConnectTimeout` en `native/internal/rpc/client.go`). Un nodo apagado no contesta a la conexión y uno colgado la acepta pero no completa el saludo TLS: los dos tardan lo mismo. Con 3 respuestas la consulta es concluyente (`withdrawal_checked = true`) y empieza a sonar a los **1,86 s**, frente a 0,08 s sin fallos. Termina entera, sin cortes, con 17 cambios de fuente y solo con `store-1`, `store-3` y `store-5`.

**Recuperación.** Antes del fallo había 80 objetos. A los **69,2 s** del primer fallo, `store-1`, `store-3` y `store-5` tenían los 80 cada uno (`cluster.sh status`: de 52, 43 y 51 objetos a 80): 3 copias de todo en los almacenes accesibles, sin que nadie interviniera y con los dos fallos todavía presentes. Domina el plazo de dar un almacén por perdido (60 s); los 9 s restantes son la espera hasta la siguiente ronda de reparación más la copia. Queda dentro del objetivo de `decisions.md` («Cómo se recupera la redundancia perdida»; G54 en la parte 1): `DTN_STORE_LOST_SECONDS` más dos periodos de reparación, 120 s con los valores por defecto.

**Vuelta.** A los 150 s se deshicieron los dos fallos (`start` y `resume`). Los cinco respondieron a los 0,6 s, `store-4` en su segunda encarnación. Ningún objeto tenía menos de 3 copias, pero había 334 copias de 80 objetos, es decir, 94 de más. Se recortan cuando tienen más de `DTN_GC_GRACE_SECONDS` (un día).

## 4. Límites

| Límite | Evidencia |
|---|---|
| **Más de F = 2 almacenes fuera.** Si caen los 3 almacenes de un objeto, ese objeto no se puede leer, y una subida necesita 3 almacenes. | Control negativo de E3: con el tercer almacén del segmento también apagado, las subidas terminan con `Unavailable`, las búsquedas responden `complete = false` y no se recuperan las 3 copias. |
| **Una partición que deja al cliente con dos almacenes.** En ese lado no se sube ni se retira nada; se busca y se reproduce solo lo que tenga alguna copia allí, sin poder comprobar las retiradas, y una pista puede cortarse a la mitad. | E6.3 y E6.3b (sección 4.1). |
| **Lentitud mientras un almacén no contesta.** Una orden que tiene que preguntar a todos (consulta de lápidas, búsqueda) espera a que se abandone la conexión con ese almacén: 2 s desde que arrancó la orden (`MinConnectTimeout`), y 200 ms más del saludo. Arrancar una reproducción pasa de 0,08 a 1,9 s. | E3 (2,0–2,5 s por subida o búsqueda), E6.2 (1,86 s), E6.3 (2,0–2,2 s). |
| **Un nodo apagado no avisa.** Para el cliente, un nodo apagado se comporta como uno colgado: no hay conexión rechazada, solo silencio. Lo descubren el retraso de duplicación (20 ms) y el plazo de sospecha (200 ms). En cambio, un proceso muerto en un nodo vivo (`crash`) no ralentiza nada. | E6.2: el intento a `store-4` apagado termina `cancelled` a los 200 ms, igual que el de `store-2` colgado. E3: los pares de `crash` sin otro fallo que no conteste mantienen las subidas en 0,3–0,4 s. |
| **La redundancia tarda en volver con los plazos por defecto.** Durante ese tiempo, un tercer fallo en uno de los almacenes que quedan deja algún objeto sin ninguna copia accesible. | E6.2: 69,2 s con `DTN_STORE_LOST_SECONDS` = 60, frente a 9–13 s en E3 con 5. |
| **Copias de más tras un fallo largo.** Al volver los almacenes sobran copias durante un día. No es un error, pero cambia lo que se puede leer después, como se vio en E6.3. | E6.2: 334 copias de 80 objetos. |

### 4.1 Una partición que deja al cliente con dos almacenes (E6.3 y E6.3b)

`cluster.sh partition client,store-1,store-2 store-3,store-4,store-5` deja al cliente con `store-1` y `store-2`, menos de N = 3. `decisions.md`, «Qué pasa durante una partición», fija lo que debe pasar en ese lado. Esto es lo que pasó:

| Orden | E6.3 (después de E6.2) | E6.3b (clúster limpio) |
|---|---|---|
| `upload` | `Unavailable`, código 4, en 2,2 s; nada escrito | `Unavailable`, código 4, en 2,0 s; nada escrito |
| `search tono` y `list` | Código 0 en 2,0 s, `complete = false`, `unreachable` = store-3, store-4, store-5; las 3 pistas | Igual, pero solo 2 pistas: el manifiesto de la de 440 Hz solo está al otro lado |
| `play` 440 Hz (20 s) | Entera, `withdrawal_checked = false` | `Unavailable`, código 4, en 2,0 s, sin sonar: el manifiesto no está en los almacenes que responden y los otros 3 no contestan |
| `play` 523 Hz (60 s) | Entera, `withdrawal_checked = false` | Entera, `withdrawal_checked = false` |
| `play` 659 Hz (60 s) | Entera, `withdrawal_checked = false` | Suena 12 s, se corta 17,9 s esperando el segmento 6 y termina con `Unavailable` (código 4) a los 31,8 s: «no replica of segment 6 answered for 30s» |
| Tras `heal` | `upload` confirmado en 0,5 s; `search` con `complete = true` | Igual |

La traza de la subida fallida en E6.3b (`E6-resultados/e63b-traza-upload.txt`) lo explica entero en 12 líneas: `store-1` y `store-2` responden a la consulta de lápidas a los 374 ms; los otros tres terminan con `Unavailable` a los 1 794 ms, cuando se abandonan sus conexiones; el cliente termina con «cannot rule out that the track was withdrawn: too many stores unreachable; nothing was written», y **no hay ninguna línea `put`**.

La diferencia entre E6.3 y E6.3b es la reparación de E6.2, que dejó en `store-1` una copia de todo que todavía no se había recortado. Con el clúster limpio, cada objeto está solo en los 3 primeros almacenes de su orden, y en una pista de 31 segmentos lo probable es que alguno tenga sus 3 copias al otro lado: entonces la reproducción se corta. En ningún caso sonó un segmento equivocado: el cliente comprueba que los bytes de cada objeto corresponden a su identificador antes de usarlos (`native/internal/rpc/client.go`), y lo que no llega termina en `Unavailable`.

## 5. Registros de experimento

Común a todos:

- **Clúster:** cinco nodos (S = 5, N = 3), cada uno en su contenedor, levantados con `native/deploy/cluster.sh up` sobre el commit `ed0c596` (`feat/fault-pairs`). El cliente es esta misma máquina (10.77.0.1).
- **Configuración:** los plazos por defecto de `docs/decisions.md` («Tabla de parámetros»), salvo `DTN_MIN_WRITE_MBPS` = **2,5**, el valor que fija la tarea 19 para la versión nativa (en `ed0c596` el valor por defecto todavía es 10; se pasa a los nodos y al cliente como variable de entorno). Con los plazos por defecto: `DTN_STORE_LOST_SECONDS` = 60, `DTN_REPAIR_INTERVAL_SECONDS` = 30, `DTN_PROBE_INTERVAL_SECONDS` = 5, `DTN_SEARCH_TIMEOUT_MS` = 2000, `DTN_GIVE_UP_SECONDS` = 30 y `DTN_GC_GRACE_SECONDS` = 86 400.
- **Audio:** tonos generados con `ffmpeg`, con licencia propia. Segmentos de 2 s.
- **Otros plazos que se ven en las trazas:** `DTN_HEDGE_MIN_MS` = 20 y `DTN_TIMEOUT_MIN_MS` = 200, también por defecto.
- **Entorno:** ejecutado el 29 de diciembre de 2026 en Linux x86-64 con 2 núcleos y Docker 29.10.2, en el entorno de Claude, no en la Mac. Nodos compilados con `golang:1.26.8-alpine`; cliente con Go 1.27.5; ffmpeg 6.1.1. El mismo tono da siempre el mismo `track_id`.
- **Guion:** `docs/experiments/E6-trazas.sh`. Los datos de este documento son de la primera ejecución; la repetición está en `E6-resultados/repeticion/`.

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

| Campo | Valor |
|---|---|
| Evidencia | `E6-resultados/e61-traza.txt` (salida de `cluster.sh trace`), `e61-registros.jsonl` (las líneas JSON del `op_id`), `e61.txt` (salida de `comprobar_subida.py`). |
| Resultado observado | Se cumplen las cinco predicciones. 14 objetos (13 más el manifiesto), cada uno en los 3 primeros almacenes de su orden; 42 escrituras confirmadas, todas en el primer intento. Las lápidas, de 359,9 a 362,3 ms, con 5 de 5 respuestas. El manifiesto empieza 2,3 ms después de la última confirmación de los demás objetos. 421,6 ms en total: 360 ms de trabajo local y 61 ms de red. Hubo 11 segmentos de audio, no unos 10: el último dura 20 ms. |
| Conclusión | La subida hace lo que dice `decisions.md`, en ese orden, y `cluster.sh trace` permite seguirla entera con un solo `op_id`. |
| Incertidumbre restante | Una subida pequeña y sin fallos, repetida una vez con el mismo resultado. Con objetos grandes o almacenes lentos, la traza tendría reintentos y su orden dependería de los plazos de escritura (`DTN_MIN_WRITE_MBPS`). |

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

| Campo | Valor |
|---|---|
| Evidencia | `E6-resultados/e62-traza-a.txt` y `e62-traza-b.txt` (trazas), `e62-registros-a.jsonl` y `e62-registros-b.jsonl`, `e62-play-a.jsonl` y `e62-play-b.jsonl` (eventos de las reproducciones), `faults.jsonl` (hora de cada fallo) y `e62.txt` (resumen, con `cluster.sh status` tras el fallo, tras la recuperación y tras deshacerlo). |
| Resultado observado | Había 80 objetos, no unos 70. Los dos fallos, a los 5,1 s: `kill store-4` y `freeze store-2`, los dos primeros del orden del segmento 15 (`store-4`, `store-2`, `store-5`, `store-1`, `store-3`). 0 cortes en las dos reproducciones, 31 de 31 segmentos en cada una. El segmento 15 lo sirvió `store-5`, el tercero de su orden, con 22,5 ms de espera y `reason=suspect`. La segunda reproducción empezó a los 1,86 s con `withdrawal_checked = true`. 3 copias de todo en los almacenes accesibles a los 69,2 s. Al deshacer, los cinco respondieron en 0,6 s, ningún objeto quedó con menos de 3 copias y había 94 copias de más. **Fallan dos partes de la predicción.** El nodo apagado no respondió con error: su primera petición se quedó sin respuesta, como la del colgado, y se resolvió duplicando a los 20 ms y sospechando a los 200 ms. Y aunque la segunda reproducción tardó lo previsto, la causa no fue el plazo de la consulta de lápidas (`DTN_SEARCH_TIMEOUT_MS`) sino el plazo de conexión de gRPC (`MinConnectTimeout`), los dos de 2 s. |
| Conclusión | Se cumple la afirmación: con dos almacenes fuera, el cliente sigue sonando y la redundancia vuelve sola, en unos 70 s con los plazos por defecto. La traza enseña el mecanismo petición a petición: duplicación, sospecha y salto de los sospechosos. Un nodo apagado y uno colgado son indistinguibles para el cliente. |
| Incertidumbre restante | Dos ejecuciones de un solo par con los plazos por defecto (la segunda, 70,9 s); los otros 14 solo se midieron con plazos cortos (E3). La recuperación se comprobó cada segundo, más lo que tarda `docker exec`, así que los 69,2 s tienen un error de 1–2 s. Unos 80 objetos: con un catálogo grande domina el tiempo de copiar. |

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

| Campo | Valor |
|---|---|
| Evidencia | `E6-resultados/e63.txt` (resumen, con qué objetos de cada pista tenían copia a este lado), `e63-traza-upload.txt`, `e63-search.json`, `e63-list.json`, `e63-play-*.jsonl`, `e63-traza-play-*.txt` y lo mismo tras `heal`. El JSON del error de `upload` (`e63-upload.json`) se copió de la terminal: esa primera versión del guion no guardaba la salida de errores. |
| Resultado observado | A y B fueron `store-1` y `store-2`. `upload`: código 4 en 2,2 s, sin ninguna escritura en la traza. `search` y `list`: código 0 en 2,0 s, `complete = false`, las 3 pistas. Las 3 pistas sonaron enteras, con `withdrawal_checked = false` y 1,86–1,98 s para empezar. Tras `heal`, `upload` en 0,5 s y `search` con `complete = true`. **Falla la predicción de que una pista de 60 s no sonaría entera:** la reparación de E6.2 había dejado en `store-1` una copia de cada objeto (13 de 13, 33 de 33 y 33 de 33), y la predicción no lo tuvo en cuenta. |
| Conclusión | Se cumplen las garantías de escritura y de aviso: nada se escribe y cada lectura dice que puede estar incompleta. La rama que termina en `Unavailable` no se pudo ver porque las copias de más de un fallo anterior la evitaron. De ahí E6.3b. |
| Incertidumbre restante | La de E6.3b. |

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

| Campo | Valor |
|---|---|
| Evidencia | `E6-resultados/e63b.txt`, `e63b-traza-upload.txt`, `e63b-upload.json`, `e63b-search.json`, `e63b-list.json`, `e63b-play-*.jsonl`, `e63b-traza-play-*.txt` y lo mismo tras `heal`. |
| Resultado observado | Se cumple todo. `upload`: código 4 en 2,0 s, sin escrituras. `search` y `list`: código 0 en 2,0 s, `complete = false`, solo las pistas de 523 y 659 Hz. 440 Hz: código 4 en 2,0 s, sin sonar («not found in the stores that answered, but 3 did not»). 523 Hz: entera, 0 cortes, `withdrawal_checked = false`. 659 Hz: empieza a los 1,89 s, se corta a los 13,9 s (tras 12 s de audio), el corte dura 17,9 s y termina con `Unavailable` (código 4) a los 31,8 s, 30 s después de pedir el segmento 6. Esto corrige también la predicción de E6.3, que decía «a los 30 s del corte»: el plazo cuenta desde que se pide el segmento, no desde el corte. Tras `heal`, `upload` en 0,5 s y `search` con `complete = true` y las cuatro pistas. |
| Conclusión | En el lado pequeño de una partición, el sistema da todo el servicio que puede sin romper ninguna garantía: no escribe, avisa de que las respuestas pueden estar incompletas, reproduce lo que tiene a mano y termina con `Unavailable` cuando falta algo, en vez de entregar otra cosa. El cliente sí lo nota: una pista puede cortarse a la mitad, y ese es el límite que se declara. |
| Incertidumbre restante | Una partición concreta, ejecutada dos veces con el mismo resultado. El cliente estaba en el lado pequeño; el lado grande lo cubre `decisions.md` con su medida del tiempo de reconciliación. No se probó una retirada en el lado pequeño, cuyo resultado incierto describe `decisions.md`. |
