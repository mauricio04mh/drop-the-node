# Informe, parte 2: una operación de principio a fin y dos fallos a la vez

Esta parte sigue una operación real por todos los procesos que toca y explica por qué el sistema aguanta dos fallos cualesquiera a la vez. Los datos salen de los experimentos [E3](../experiments/E3-pares-de-fallos.md) (todos los pares de fallos) y [E6](../experiments/E6-trazas.md) (las trazas), sobre cinco nodos en contenedores. La arquitectura, los componentes y las decisiones están en la [parte 1](1-servicio-y-arquitectura.md) y en [decisions.md](../decisions.md).

## 1. Cómo se sigue una operación

El cliente crea un **`op_id`** por operación (una subida, una búsqueda, una reproducción) y lo envía en cada petición. Cliente y almacenes escriben ese mismo `op_id` en todas las líneas que registran por ella, así que `cluster.sh trace OP_ID` puede reunirlas y mostrarlas juntas (ver «Cómo se observa el sistema» en `decisions.md`).

En las trazas de abajo:

- La primera columna son los **milisegundos** desde la primera línea.
- `store-3#1` es `store-3` en su primera **encarnación**: el número crece cada vez que se relanza.
- El **intento** numera las peticiones de la operación sobre un mismo objeto. El 2 es una repetición o un duplicado del 1.

El orden entre nodos vale lo que valgan sus relojes. Aquí es fiable, porque los cinco contenedores comparten el de la máquina. En máquinas distintas, lo que relaciona con seguridad una línea del almacén con la petición del cliente es el `op_id` junto con el intento.

## 2. Una subida, salto a salto (E6.1)

Subida de un tono de 20 s al sistema sano y vacío. La traza completa tiene 143 líneas ([`e61-traza.txt`](../experiments/E6-resultados/e61-traza.txt)); estos son sus pasos.

| MS | Dónde | Qué pasa |
|---|---|---|
| 0 | Cliente | Empieza la operación `upload`. Todo lo que sigue hasta los 360 ms es local: validar los metadatos, copiar el archivo a una carpeta privada, recodificarlo con ffmpeg en segmentos de 2 s y calcular el identificador SHA-256 de cada objeto. El identificador de la pista es el del manifiesto, así que se conoce antes de escribir nada. |
| 359,9–362,3 | Cliente → los 5 almacenes | **Consulta de lápidas**, en paralelo. Cada almacén comprueba el certificado del cliente (`caller=uploader/uploader`: TLS mutuo y papel `uploader`) y responde en 1,1 ms como mucho. El cliente tiene las 5 respuestas a los 3,2 ms de enviar la consulta. Con 3 bastaría para que la consulta fuera concluyente (S − N + 1). Ninguna lápida: se puede escribir. |
| 366,0–418,0 | Cliente → 3 almacenes por objeto | **Escrituras.** 13 objetos (el original, el segmento de inicio y 11 segmentos de audio: 10 de 2 s y uno de 20 ms), cada uno en los 3 primeros almacenes de su orden de colocación, hasta 8 a la vez (`DTN_UPLOAD_PARALLELISM`). El plazo de cada escritura sale de su tamaño y de `DTN_MIN_WRITE_MBPS` = 2,5. Cada una tarda entre 0,7 y 24 ms en el almacén, y entre 2,4 y 48 ms vista desde el cliente. |
| 418,6 | Cliente → `store-3`, `store-4`, `store-5` | **El manifiesto, el último**, 0,6 ms después de recibir la última confirmación de los demás objetos. Desde este momento la pista es visible y está confirmada con 3 réplicas. |
| 421,6 | Cliente | Termina la operación con `result=ok` y el cliente imprime el `track_id`. |

Los 14 objetos fueron a los 3 primeros almacenes de su orden de colocación. Por ejemplo:

| Objeto | Almacenes |
|---|---|
| Original | store-1, store-2, store-4 |
| Segmento 0 | store-1, store-2, store-4 |
| Segmento 5 | store-3, store-4, store-5 |
| Segmento 9 | store-2, store-3, store-5 |
| Manifiesto | store-3, store-4, store-5 |

Cada objeto tiene su propio orden, así que las copias se reparten entre los cinco. La lista entera está en [`e61.txt`](../experiments/E6-resultados/e61.txt).

Lo que enseña la traza:

- **Un único `op_id` atraviesa los seis procesos:** el cliente y los cinco almacenes.
- **Todas las peticiones son el primer intento.** Sin fallos no hay reintentos ni duplicados.
- **El coste está en el cliente:** 360 ms de recodificar frente a 61 ms de red. La subida no pasa por ningún intermediario: el cliente calcula la colocación y escribe directamente en cada almacén, y en la traza no aparece ninguna petición entre almacenes.
- **El orden protege la garantía de «confirmada»:** nada se escribe antes de descartar las lápidas, y el manifiesto, que es lo que hace visible la pista, va después de que todo lo demás tenga sus 3 copias.

## 3. Dos fallos a la vez

### 3.1 Por qué se aguanta cualquier par

**De todos los componentes, solo la caída de un almacén quita algo a los demás.** Por eso cualquier par se reduce a cuántos almacenes deja fuera:

| Cae | Qué se pierde | Almacenes que quita |
|---|---|---|
| El almacén | Su copia de cada objeto, hasta que su supervisor lo relanza | 1 |
| El supervisor | Lo mismo que el nodo: es su primer proceso, y el contenedor muere con él | 1 |
| El nodo, su red o su disco | La copia de ese almacén, hasta que vuelve o se repone en otro | 1 |
| Un cliente, su `ffmpeg` o el panel | Lo que estaba haciendo ese cliente. No guarda nada que necesiten los demás | 0 |
| Las herramientas del operador | Nada del servicio: ningún proceso las llama | 0 |

La reparación no aparece como componente aparte porque corre dentro de cada almacén. No hay ningún proceso central cuya caída sume otra pérdida.

**Un par quita, como mucho, F = 2 almacenes.** Con S = 5 y N = 3 quedan tres, y basta para todo:

- **Leer:** cada objeto tiene 3 copias en almacenes distintos, así que queda al menos N − F = **1**. Una basta: los objetos no cambian, y el hash dice si la copia es buena.
- **Escribir:** quedan S − F = **3** almacenes, justo los que pide una escritura.
- **Buscar y comprobar retiradas:** lo confirmado está en 3 almacenes y solo callan 2, así que alguno de los que responden lo tiene.
- **Volver a 3 copias:** en los tres que quedan hay al menos una copia de cada objeto, tres sitios donde guardarlo y tres procesos que reparan.

El resultado no depende de qué fallo sea, pero sí **cómo se nota**. Los cinco fallos que quitan un almacén se agrupan en tres clases:

| Clase | Fallos | Qué ve el cliente | Qué hace falta para recuperarse |
|---|---|---|---|
| Vuelve solo, con sus datos | `crash` | Un error inmediato, durante una décima de segundo | Nada: no se ha perdido ninguna copia |
| No contesta | `kill`, `freeze`, `isolate` | Silencio: espera hasta vencer un plazo | Darlo por perdido y copiar lo que tenía |
| Vuelve sin datos | `lose-disk` | Que ese almacén no tiene el objeto | Copiar lo que tenía, sin esperar a darlo por perdido |

**Comprobación.** E3 provoca los 15 pares que salen de combinar esos cinco fallos, siempre en dos almacenes que guardan **el mismo segmento**, que es el peor caso: de él queda una sola copia. Mientras tanto, un cliente reproduce, otro sube y otro busca.

| Pares | Cortes | Operaciones fallidas | 3 copias otra vez, desde el fallo |
|---|---|---|---|
| Solo con `crash` | 0 | 0 | 0,1–0,3 s |
| Con `lose-disk`, sin ninguno que no conteste | 0 | 0 | 1,6–3,2 s |
| Con alguno que no contesta | 0 | 0 | 9,1–12,6 s |

Son cuatro rondas de los 15 pares en dos máquinas, con plazos cortos: un almacén se da por perdido a los 5 s y no a los 60. Con los de por defecto, tres de los pares se recuperaron en 67–72 s. El coste es la lentitud: mientras un almacén no contesta, cada subida o búsqueda tarda unos 2 s. Con un **tercer** almacén apagado la prueba falla, como debe: queda fuera de lo que se promete.

**Lo que los pares no incluyen** se probó aparte, también con un nodo apagado y con 0 cortes en todas las ejecuciones:

| Segundo problema | 3 copias otra vez |
|---|---|
| Otro nodo apagado, con 40 veces más objetos | 13–14 s, frente a 9 |
| Se apaga el almacén que estaba reparando | 10–12 s |
| Otro nodo pierde el 10 % de los paquetes | 10–11 s |
| Otro nodo responde con 400 ms de retraso | 20–23 s |

El último descubrió un defecto. El almacén lento respondía, así que nadie lo daba por perdido, pero las copias que le tocaban no llegaban a tiempo, y nadie las hacía por él: en una ejecución seguían faltando a los 90 s. Ahora, si un objeto sigue incompleto tras dos periodos de reparación, lo copia el siguiente almacén que lo tiene. La cifra de la tabla es ya con esa corrección.

### 3.2 Un par trazado: un nodo apagado y otro colgado (E6.2)

Se elige `kill` + `freeze` porque son dos fallos de la clase que más cuesta: ninguno contesta. Los plazos son los de por defecto, con 60 s para dar un almacén por perdido.

El cliente reproduce una pista de 60 s, de 31 segmentos. El segmento 15 tiene sus copias en `store-4`, `store-2` y `store-5`, por ese orden de preferencia. A los 5 s de reproducción se apaga `store-4` y se cuelga `store-2`: solo queda la copia de `store-5`.

**La misma reproducción, antes y durante el fallo.** El segmento 10 se pidió con todo sano; el 15, con los dos almacenes caídos:

| | Segmento 10, sano | Segmento 15, con los dos fallos |
|---|---|---|
| Primera petición | A `store-2`, su preferido | A `store-2`: `store-4`, el preferido, ya era sospechoso y se salta |
| Respuesta | En 0,4 ms | Ninguna: está colgado |
| A los 20 ms | — | Segunda petición, a `store-5`, que responde en 0,7 ms |
| Espera total | **1,9 ms** | **22,5 ms** |
| Después | — | A los 200 ms `store-2` pasa también a sospechoso |
| Lo que se oye | El segmento 10 | El segmento 15, sin corte: había 16 s de audio por delante |

La reproducción entera, paso a paso ([`e62-traza-a.txt`](../experiments/E6-resultados/e62-traza-a.txt)):

| t | Qué pasa |
|---|---|
| 0,08 s | Empieza a sonar (`time_to_start` = 0,076 s). Los cinco almacenes respondieron a la consulta de lápidas. |
| 5,1 s | Se apaga `store-4` y, 0,1 s después, se cuelga `store-2`. |
| 8,08 s | **Primer encuentro con el nodo apagado.** El segmento 12 prefiere `store-4`. El intento 1 va allí y no vuelve: el contenedor ya no existe y los paquetes a su IP se pierden sin que nadie conteste. A los 20 ms (`DTN_HEDGE_MIN_MS`) sale el intento 2, **duplicado**, a `store-3`, que lo sirve en 0,4 ms. |
| 8,28 s | A los 200 ms (`DTN_TIMEOUT_MIN_MS`) el intento 1 se abandona y el cliente marca `store-4` como **sospechoso**. |
| 14,08 s | **El segmento elegido.** `store-4` es sospechoso y se salta. El intento 1 va a `store-2`, colgado. A los 20 ms, el intento 2 va a `store-5`, que lo sirve en 0,7 ms: el segmento llega con 22,5 ms de espera. |
| 14,28 s | A los 200 ms se abandona el intento a `store-2` y queda también sospechoso. |
| 18–44 s | Cada segmento que preferiría `store-2` o `store-4` va directamente a otra réplica, sin esperar: 8 cambios de fuente más. |
| 60,08 s | Termina: 31 de 31 segmentos, **0 cortes**, 10 cambios de fuente. |

Las líneas del segmento 15 en la traza, sin los campos que no hacen falta para leerla:

```
14097.2  store-5#1  request   2  call=get caller=listener/listener id=e0f6ca22d2…
14097.9  store-5#1  response  2  call=get caller=listener/listener id=e0f6ca22d2… ms=0.716 result=ok
14098.6  client#    attempt   2  call=get ms=2.011 result=ok store=store-5
14098.8  client#    play event   data={"preferred":"store-4","reason":"suspect","store":"store-5"} kind=source_switch segment=15
14098.8  client#    play event   data={"store":"store-5","wait_ms":22.5} kind=segment_received segment=15
14277.1  client#    suspect      reason=timeout store=store-2
14277.5  client#    attempt   1  call=get ms=201.206 result=cancelled store=store-2
```

El intento 1 a `store-2` no aparece del lado del almacén: un almacén colgado no registra nada. Solo lo ve el cliente, cuando lo abandona.

**Empezar con los fallos ya provocados cuesta más que seguir sonando.** Otra reproducción, que arranca con los dos almacenes caídos, tarda **1,86 s** en sonar, frente a 0,08 s sin fallos. Tiene ya las respuestas de los tres almacenes sanos a los 8 ms, y bastan para saber que la pista no está retirada, pero espera también a los otros dos hasta que vence el plazo de conexión, de 2 s (`MinConnectTimeout`). Después suena entera y sin cortes.

**Recuperación.** A los **69,2 s** del fallo había otra vez 3 copias de los 80 objetos, en `store-1`, `store-3` y `store-5`, sin que nadie interviniera y con los dos fallos todavía presentes. Casi todo es la espera para dar un almacén por perdido (60 s); el resto, hasta la siguiente ronda de reparación, y la copia. Queda dentro del objetivo declarado, 120 s (G52).

**Vuelta.** A los 150 s se deshicieron los dos fallos, y los cinco almacenes respondieron en 0,6 s. Ningún objeto tenía menos de 3 copias; sobraban 94, que la limpieza recorta pasado `DTN_GC_GRACE_SECONDS` (un día).

## 4. Límites

| Límite | Evidencia |
|---|---|
| **Más de F = 2 almacenes fuera.** Si caen los 3 almacenes de un objeto, ese objeto no se puede leer, y una subida necesita 3 almacenes. | Control negativo de E3: con el tercer almacén del segmento también apagado, las subidas terminan con `Unavailable`, las búsquedas responden `complete = false` y no se recuperan las 3 copias. |
| **Una partición que deja al cliente con dos almacenes.** En ese lado no se sube ni se retira nada; se busca y se reproduce solo lo que tenga alguna copia allí, sin poder comprobar las retiradas, y una pista puede cortarse a la mitad. | E6.3 y E6.3b (sección 4.1). |
| **Lentitud mientras un almacén no contesta.** Subir, buscar y empezar a reproducir preguntan a todos los almacenes, y esperan unos 2 s al que no contesta. | E3: 2,0–2,5 s por subida o búsqueda. E6.2: 1,86 s en empezar a sonar. |
| **Un nodo apagado no avisa.** Para el cliente, un nodo apagado se comporta como uno colgado: no hay conexión rechazada, solo silencio. Lo descubren el retraso de duplicación (20 ms) y el plazo de sospecha (200 ms). En cambio, un proceso muerto en un nodo vivo (`crash`) no ralentiza nada. | E6.2: la petición al nodo apagado se abandona a los 200 ms, igual que la del colgado. E3: con `crash` + `crash`, las subidas siguen en 0,3 s. |
| **La redundancia tarda en volver con los plazos por defecto.** Durante ese tiempo, un tercer fallo en uno de los almacenes que quedan deja algún objeto sin ninguna copia accesible. | E6.2: 69,2 s con el plazo de 60 s para dar un almacén por perdido, frente a 9–13 s en E3 con el de 5. |
| **Un almacén vivo pero muy lento retrasa la reparación.** Hay que esperar dos periodos más a que otro haga sus copias. | E3: 20–23 s, frente a 9–13 s, con plazos cortos. |
| **Copias de más tras un fallo largo.** Al volver los almacenes sobran copias durante un día. No es un error, pero cambia lo que se puede leer después (sección 4.1). | E6.2: 334 copias de 80 objetos. |

### 4.1 Una partición que deja al cliente con dos almacenes (E6.3 y E6.3b)

La partición deja al cliente con `store-1` y `store-2`, menos de los N = 3 que hacen falta para escribir. Se probó con tres pistas recién subidas (E6.3b):

| Orden | Resultado |
|---|---|
| Subir | `Unavailable` en 2,0 s. **No se escribe nada:** con solo 2 almacenes no se puede descartar que la pista esté retirada |
| Buscar y listar | Responden en 2,0 s con `complete = false` y los nombres de los 3 que faltan. Salen 2 de las 3 pistas: el manifiesto de la otra solo está al otro lado |
| Reproducir la pista cuyo manifiesto está al otro lado | `Unavailable` en 2,0 s, sin sonar |
| Reproducir una pista con todo a este lado | Suena entera y avisa de que no pudo comprobar la retirada (`withdrawal_checked = false`) |
| Reproducir una pista a la que le faltan segmentos | Suena 12 s, se corta y termina con `Unavailable` a los 30 s de pedir el segmento que falta |
| Al sanar la red | Subir y buscar vuelven a funcionar con normalidad |

**En ningún caso sonó un segmento equivocado:** el cliente comprueba que los bytes corresponden al identificador antes de usarlos, y lo que no llega termina en un error.

**Un fallo anterior puede cambiar lo que se lee.** La misma partición, provocada justo después del experimento de la sección 3.2 (E6.3), dejó sonar las tres pistas enteras. La reparación había guardado en `store-1` una copia de todo, que todavía no se había recortado. Las copias de más no son un error, pero no hay que contar con ellas.
