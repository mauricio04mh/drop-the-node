# E6 · Trazas de una operación y de dos fallos

Sigue tres operaciones reales por los registros de todos los procesos, con un solo `op_id` cada una: una subida sin fallos, una reproducción con dos almacenes caídos y el uso del sistema desde el lado pequeño de una partición. La [parte 2 del informe](../informe/2-operacion-y-fallos.md) explica lo que enseñan; aquí están los registros de cada ejecución.

Las predicciones se escribieron **antes** de ejecutar. La de E6.3b se añadió después de ver E6.3 y antes de ejecutar E6.3b.

## Cómo repetirlo

Desde la raíz del repo, con Docker sobre Linux (las pruebas usan las IP de los contenedores), Go, ffmpeg, jq y python3, y en este orden:

```bash
docs/experiments/E6-trazas.sh e61    # vacía el clúster, lo levanta y traza una subida
docs/experiments/E6-trazas.sh e62    # apaga un nodo y cuelga otro durante una reproducción (4 min)
docs/experiments/E6-trazas.sh e63    # parte la red, después de e62
docs/experiments/E6-trazas.sh e63b   # vacía el clúster, vuelve a subir las pistas y parte la red
```

Los registros, las trazas y un resumen de cada paso quedan en `docs/experiments/E6-resultados/`. Cada ejecución da `op_id` nuevos.

**Repetición.** Los cuatro pasos se ejecutaron dos veces, desde cero. Los datos de este documento son de la primera; los resúmenes de la segunda están en `E6-resultados/repeticion/`. Coinciden los identificadores de las pistas, los almacenes afectados y el resultado de cada orden. La recuperación tardó 69,2 y 70,9 s.

## Configuración común

- **Clúster:** cinco nodos (S = 5, N = 3), cada uno en su contenedor, levantados con `native/deploy/cluster.sh up` sobre el commit `ed0c596`. El cliente corre en la máquina anfitriona (10.77.0.1).
- **Configuración:** los valores por defecto de `decisions.md` («Parámetros»). Los que más se notan aquí: `DTN_STORE_LOST_SECONDS` = 60, `DTN_REPAIR_INTERVAL_SECONDS` = 30, `DTN_PROBE_INTERVAL_SECONDS` = 5, `DTN_SEARCH_TIMEOUT_MS` = 2000, `DTN_GIVE_UP_SECONDS` = 30, `DTN_GC_GRACE_SECONDS` = 86 400, `DTN_HEDGE_MIN_MS` = 20 y `DTN_TIMEOUT_MIN_MS` = 200. `DTN_MIN_WRITE_MBPS` = 2,5 se pasa a mano, porque en ese commit el valor por defecto todavía era 10.
- **Audio:** tonos generados con `ffmpeg`, con licencia propia. Segmentos de 2 s.
- **Entorno:** 29 de diciembre de 2026, una máquina virtual en la nube con 2 CPU, Linux x86-64 y Docker 29.10.2. Nodos compilados con `golang:1.26.8-alpine`; cliente con Go 1.27.5; ffmpeg 6.1.1. Los `track_id` dependen de la versión de ffmpeg.

## E6.1 · Una subida, trazada

| Campo | Valor |
|---|---|
| Escenario | Clúster sano, vacío. |
| Carga | Una sola orden: `dtn --json upload` de un tono de 20 s. |
| Afirmación bajo prueba | Una subida consulta las lápidas en todos los almacenes, escribe cada objeto en los N = 3 primeros almacenes de su orden de colocación y escribe el manifiesto al final, y todo eso se puede seguir con un único `op_id` (`decisions.md`, «Cuándo se considera completa una subida» y «Cómo se observa el sistema»). |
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
| Resultado observado | Se cumplen las cinco predicciones. 14 objetos (13 más el manifiesto), cada uno en los 3 primeros almacenes de su orden; 42 escrituras confirmadas, todas en el primer intento. Las lápidas, de 359,9 a 362,3 ms, con 5 de 5 respuestas. El manifiesto sale 0,6 ms después de que el cliente reciba la última confirmación de los demás objetos. 421,6 ms en total: 360 ms de trabajo local y 61 ms de red. Hubo 11 segmentos de audio, no unos 10: el último dura 20 ms. |
| Conclusión | La subida hace lo que dice `decisions.md`, en ese orden, y `cluster.sh trace` permite seguirla entera con un solo `op_id`. |
| Incertidumbre restante | Una subida pequeña y sin fallos, repetida una vez con el mismo resultado. Con objetos grandes o almacenes lentos, la traza tendría reintentos y su orden dependería de los plazos de escritura (`DTN_MIN_WRITE_MBPS`). |

## E6.2 · `kill` + `freeze` durante una reproducción, trazado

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

## E6.3 · Partición que deja al cliente con dos almacenes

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

## E6.3b · La misma partición, con el clúster limpio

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
