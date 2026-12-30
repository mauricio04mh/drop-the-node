# E5 · Ajuste de cuatro valores con medidas

Cuatro parámetros de `decisions.md` eran valores de partida o se midieron sin red: `DTN_STORE_LOST_SECONDS`, `DTN_MIN_WRITE_MBPS`, `DTN_HEDGE_MIN_MS` y `DTN_RETRY_BUDGET`. Aquí se mide cada uno en los cinco nodos, con y sin retraso de red.

Las predicciones se escribieron **antes** de medir. Se conocían ya los resultados de E4.

## Escenario

Cinco nodos (S = 5, N = 3) con `cluster.sh`. El retraso se añade a todo lo que envían los nodos, así que alarga cada ida y vuelta en esa cantidad: **0**, **20 ms** (nodos en una misma región) y **80 ms** (nodos en continentes distintos). En los casos «con un almacén lento», uno de ellos añade 300 ms más.

| Parámetro | Valores probados | Carga | Qué se mide |
|---|---|---|---|
| `DTN_HEDGE_MIN_MS` | 0, 5, 10, 20, 50, 100 | Clientes recién conectados que leen una pista de 60 s con 8 lecturas a la vez, como al empezar a reproducir. De uno en uno, y 8 a la vez. Con todos los almacenes sanos y con uno lento | Peticiones de más por lectura; latencia p50 y p99 |
| `DTN_RETRY_BUDGET` | 0; 0,1; 0,2; 0,5; 1 | 32 clientes con 8 lecturas en curso cada uno (sobrecarga), y un cliente con 8 lecturas en curso y un almacén lento | Intentos por lectura, lecturas por segundo, latencia p99 |
| `DTN_MIN_WRITE_MBPS` | 2,5; 5; 10; 20; 40 | Escrituras de 32 KiB, 1, 10 y 50 MiB en un almacén, de una en una; y 64 escrituras de 32 KiB a la vez, como 8 subidas | Cuánto tarda cada una. Con esa distribución se calcula cuántas superarían el plazo con cada valor |
| `DTN_STORE_LOST_SECONDS` | 15, 30, 60, 120 | Un almacén se reinicia, se apaga 10 s, se apaga 40 s o no vuelve | Bytes copiados y tiempo hasta volver a tener 3 copias de todo |

La reparación con cada `DTN_MIN_WRITE_MBPS` y los casos de `DTN_STORE_LOST_SECONDS` sin retraso se repitieron en una **segunda máquina**, de 12 CPU, para que todas las ejecuciones tuvieran que copiar lo mismo.

## Predicción

| Medida | Predicción | Por qué |
|---|---|---|
| Duplicación al arrancar, sin retraso | Con mínimo 0, más del doble de peticiones de más que con 20. De 20 a 100, casi igual | Un segmento llega en pocos ms y la ráfaga del arranque lo retrasa a 10–20 ms |
| Mínimo de duplicación con 80 ms de retraso | Da igual entre 0 y 50 | El retraso adaptativo parte de la latencia medida, que ya supera los 80 ms |
| Un almacén lento, sin retraso en los demás | La latencia p99 crece con el mínimo: con 100, unos 80 ms más que con 20 | Es lo que se espera antes de pedir a otro |
| Presupuesto en sobrecarga | Más presupuesto, más intentos por lectura y menos lecturas servidas; entre 0 y 0,2, poca diferencia | E4: sin límite se sirve un 25–41 % menos |
| Presupuesto con un almacén lento | Con 0, el p99 es claramente peor que con 0,2. Por encima de 0,2 no mejora | Un almacén lento es 1 de 5, así que hay que duplicar como mucho el 20 % de las lecturas, y pronto pasa a sospechoso |
| Escrituras de una en una, sin retraso | Todas dentro del plazo con 10 MB/s, y también con 40 | El disco y la red de la máquina superan los 100 MB/s |
| Escrituras grandes con 80 ms | 50 MiB no llega a 40 MB/s, pero sí a 10 | TCP necesita varias idas y vueltas para acelerar |
| 64 escrituras pequeñas a la vez | Algunas superan el plazo con cualquiera de los valores | A 32 KiB, 10 MB/s añaden 3 ms a un plazo de 200 ms: manda `DTN_TIMEOUT_MIN_MS` |
| Almacén perdido: copias | Ninguna si vuelve antes del plazo; una copia de lo que guardaba si tarda más | Así está diseñado |
| Almacén perdido: tiempo hasta 3 copias | El plazo, más entre 5 y 40 s | Un sondeo de 5 s y como mucho una ronda de 30 s |
| Velocidad de la reparación | Por encima de 20 MB/s sin retraso y menor con 80 ms | Copia de dos en dos y con comprobación del hash |

La repetición en la segunda máquina no tiene predicción escrita: se hizo para aclarar una duda de la primera, si con 5 MB/s fallaba por el plazo o por tener más que copiar.

## Configuración

Los demás parámetros, con el valor por defecto que tenían (`DTN_MIN_WRITE_MBPS=10`).

- **Cómo se añade el retraso.** El núcleo de la máquina no incluye `netem`, así que un programa retiene los paquetes de cada nodo a su llegada. Retenerlos a la salida no sirve: impide a TCP seguir enviando, y leer 36 KB costaba 7 idas y vueltas en vez de una o dos.
- **Entre dos nodos el retraso es doble**, porque lo sufren los dos sentidos: 40 y 160 ms por ida y vuelta. Entre un cliente y un nodo es de 20 y 80 ms.
- **El almacén lento** se vuelve lento después de que los clientes se conecten. Si ya lo era, el cliente lo descarta al conectarse y no hay nada que medir.
- **TCP.** Todas las medidas usan el control de congestión `cubic`, salvo las de `DTN_STORE_LOST_SECONDS` sin retraso, que usaron `bbr`. Sin retraso no cambia la conclusión, porque el tiempo de copia es de 1–2 s frente a un plazo de 15 a 120.
- **La segunda máquina** usa el `netem` del núcleo y `cubic` en todas las medidas. El sistema llevaba dos correcciones posteriores, en la reparación y en cómo se nota que un almacén se reinició.
- **La misma carga.** En la segunda máquina, el almacén que se pierde siempre guarda tres de los cuatro originales de 26 MB: la prueba genera canciones hasta que la colocación lo cumple. Los cuatro valores se turnan, en tres vueltas.
- **Tres medidas no tienen predicción previa**, porque se añadieron después: las escrituras grandes a la vez, la reparación de originales de 26 MB según `DTN_MIN_WRITE_MBPS`, y la espera de una subida cuando un almacén se cuelga a mitad de una escritura.

Para repetirlo, desde `native/`:

```bash
make tune
```

`DTN_RESULTS=archivo` guarda los números. Tarda unas dos horas y media. Termina con fallos aunque todo vaya bien: con 10 MB/s y 80 ms no se recuperan las 3 copias, y la prueba lo señala. Solo la comparación con la misma carga, unos 28 minutos:

```bash
DTN_E2E=1 DTN_TUNE=1 go test -count=1 -v -timeout 60m -run TestTuneRepairWithTheSameLoad ./tests
```

## Evidencia recogida

En `E5-resultados/results.jsonl`, una línea JSON por medida; `environment.json` describe la máquina. Lo de la segunda, con los mismos nombres, en `E5-resultados-segunda-maquina/`.

## Resultado observado

### `DTN_MIN_WRITE_MBPS`

**¿Recupera la reparación las 3 copias?** En la primera máquina, se pierde un almacén, y entre lo que hay que copiar están los originales de 26 MB. Tiempo hasta recuperarlas, con `DTN_STORE_LOST_SECONDS=15`; «no» significa que a los 105 s seguían faltando.

| Retraso | 10 MB/s | 5 MB/s | 2,5 MB/s | 1 MB/s |
|---|---|---|---|---|
| 20 ms | 27 s, 29 s | 31 s | 28 s | 28 s |
| 80 ms | **no, no, no** | 38 s, **no, no** | 78 s, 44 s, 88 s | 43 s, 74 s, 44 s |

Con 10 MB/s, el plazo para copiar 26 MB es de 4,6 s. Con 160 ms de ida y vuelta no basta: la copia se corta, y la ronda siguiente la empieza de nuevo y la vuelve a cortar.

**Las ejecuciones no copiaron lo mismo.** Hay cuatro originales de 26 MB, y el almacén perdido no siempre guarda los mismos: cuantos más tenía, más difícil es la prueba. Con 80 ms:

| | 10 MB/s | 5 MB/s | 2,5 MB/s | 1 MB/s |
|---|---|---|---|---|
| Se recuperaron, con sus originales grandes | ninguna | 1 | 3, 3 y 3 | 2, 3 y 2 |
| No se recuperaron | las tres | dos, con 4 y 4 | ninguna | ninguna |

Con 10 no se recupera y con 2,5 sí. Entre 5 y 2,5 esta tabla no decide, porque las dos que fallaron con 5 tenían un original más.

**Con la misma carga en todas**, en la segunda máquina, con 80 ms y siempre tres originales (unos 92 MB). Tres ejecuciones de cada valor:

| | 10 MB/s | 5 MB/s | 2,5 MB/s | 1 MB/s |
|---|---|---|---|---|
| Tiempo hasta 3 copias | **no, no, no** | 79 s, 90 s, 81 s | 50 s, 81 s, 44 s | 81 s, 83 s, 78 s |
| Copias que fallaron y hubo que repetir | 62, 26, 67 | 57, 51, 24 | 0, 4, 0 | 7, 7, 4 |

- **Con 10 tampoco se recupera aquí**: a los 105 s, de los tres originales no había llegado ninguno en dos ejecuciones, y uno en la otra.
- **Con 5 sí se recupera**, pero fallan entre 24 y 57 copias en el primer intento, y las completa una ronda posterior.
- **Con 2,5 casi no falla ninguna**, y dos de las tres ejecuciones terminaron en la primera ronda.
- **Con 1 no va mejor que con 2,5.** Las pocas copias que fallan obligan a esperar otra ronda. No se investigó por qué fallan.

**Escrituras de un cliente que superan el plazo**, con el plazo mínimo por defecto, de 200 ms y todos los almacenes sanos:

| Retraso | Escrituras | 10 MB/s | 5 MB/s | 2,5 MB/s | 1 MB/s |
|---|---|---|---|---|---|
| 0 | todas las de 1 MiB o más | 0 de 158 | 0 | 0 | 0 |
| 20 ms | 10 MiB, 8 a la vez | 7 de 40 | 0 | 0 | 0 |
| 80 ms | 1 MiB | 60 de 60 | 60 | 0 | 0 |
| 80 ms | 10 MiB | 4 de 20 | 0 | 0 | 0 |
| 80 ms | 50 MiB | 4 de 20 | 0 | 0 | 0 |
| 80 ms | 10 MiB, 8 a la vez | 12 de 40 | 8 | 7 | 0 |
| 80 ms | 50 MiB, 3 a la vez | 4 de 18 | 0 | 0 | 0 |
| 80 ms | 32 KiB, 64 a la vez | 73 de 1920 | 72 | 71 | 71 |

Con 20 ms, los demás tamaños no superaron el plazo con ninguno de los cuatro valores, salvo 1 de 1920 escrituras de 32 KiB.

**Lo que cuesta un plazo largo.** Un almacén se cuelga mientras recibe un original de 26 MB. Tiempo desde que se cuelga hasta que termina la subida:

| 10 MB/s | 5 MB/s | 2,5 MB/s | 1 MB/s |
|---|---|---|---|
| 4,5 / 4,7 / 4,7 s | 7,8 / 7,7 / 5,2 s | 13,0 / 11,8 / 13,0 s | 5,1 / 5,3 / 13,8 s |

Las 12 subidas terminaron bien. La espera tiene un techo de unos 13 s: es lo que tarda la conexión en comprobar que el otro lado no responde (10 s sin actividad más 3 s de espera). Los valores de unos 5 s con 5 y 1 MB/s son, probablemente, repeticiones en las que el original ya estaba escrito cuando el almacén se colgó.

### `DTN_STORE_LOST_SECONDS`

Sin retraso de red. El almacén guarda unos 360 de los 613 objetos. En la primera máquina:

| Valor | Se reinicia el proceso | Apagado 10 s | Apagado 40 s | No vuelve: tiempo hasta 3 copias |
|---|---|---|---|---|
| 15 s | nada que copiar | nada | **copia de más: 92 MB** | 27 s |
| 30 s | nada | nada | **copia de más: 39 MB** | 42 s |
| 60 s (por defecto) | nada | nada | nada | 71 s |
| 120 s | nada | nada | nada | 128 s |

Un proceso que muere vuelve en 0,6–0,9 s (0,5 en la segunda máquina). Recuperar las 3 copias cuesta el plazo más 8–12 s.

En la segunda, con tres originales grandes en todos los casos:

| Valor | Se reinicia el proceso | Apagado 10 s | Apagado 40 s | No vuelve: tiempo hasta 3 copias |
|---|---|---|---|---|
| 15 s | nada que copiar | nada | **copia de más: 92 MB** | 25 s |
| 30 s | nada | nada | **copia de más: 91 MB** | 41 s |
| 60 s (por defecto) | nada | nada | nada | 71 s |
| 120 s | nada | nada | nada | 131 s |

Los MB copiados no dependen del plazo, sino de lo que guardaba el almacén: unos 12 MB de segmentos y manifiestos, más 26 por cada original grande que le tocó. Por eso en la primera máquina salen 92 y 39 MB, tres originales y uno, y en la segunda lo mismo con los dos plazos.

### `DTN_HEDGE_MIN_MS`

Un cliente que empieza a leer. Cada celda: peticiones de más por cada 100 lecturas · latencia p99.

| Situación | 0 | 5 | 10 | 20 (por defecto) | 50 | 100 |
|---|---|---|---|---|---|---|
| Sin retraso | 6 · 16 ms | 5 · 18 | 3 · 14 | 0,5 · 18 | 0 · 18 | 0 · 12 |
| Sin retraso, un almacén lento | 21 · 23 ms | 14 · 22 | 13 · 23 | 7 · 27 | 7 · 54 | 7 · 104 |
| 20 ms | 0 · 73 ms | 0 · 70 | 0 · 88 | 0 · 70 | 0 · 71 | 0 · 70 |
| 20 ms, un almacén lento | 7 · 204 ms | 7 · 204 | 7 · 210 | 7 · 205 | 7 · 204 | 7 · 205 |
| 80 ms | 0 · 250 ms | 0 · 251 | 0 · 325 | 0 · 251 | 0 · 251 | 0 · 252 |
| 80 ms, un almacén lento | 7 · 745 ms | 7 · 746 | 7 · 746 | 7 · 746 | 7 · 746 | 7 · 743 |

Con 8 clientes a la vez y sin retraso, la máquina se queda sin CPU y se duplica mucho más: 62 de cada 100 lecturas con 20, 45 con 50 y 21 con 100. La latencia p99 fue de 119, 106 y 98 ms.

### `DTN_RETRY_BUDGET`

Tres repeticiones de cada valor.

| Situación | Medida | 0 | 0,1 | 0,2 (por defecto) | 0,5 | 1 |
|---|---|---|---|---|---|---|
| Un almacén lento, sin retraso | p99 (ms) | 46 / 46 / 46 | 47 / 45 / 45 | 20 / 21 / 20 | 20 / 20 / 21 | 21 / 20 / 22 |
| Un almacén lento, 20 ms | p99 (ms) | 85 / 84 / 83 | 84 / 83 / 83 | 78 / 78 / 79 | 49 / 48 / 49 | 49 / 47 / 48 |
| Sobrecarga, sin retraso | Intentos por lectura | 2,0 / 1,8 / 2,0 | 2,0 / 1,8 / 2,0 | 2,0 / 1,9 / 1,8 | 1,9 / 1,9 / 1,8 | 2,1 / 2,2 / 2,1 |
| Sobrecarga, sin retraso | Lecturas por segundo | 1004 / 1203 / 1050 | 1004 / 1092 / 1047 | 1054 / 1014 / 1153 | 1064 / 1026 / 1233 | 1070 / 878 / 1038 |
| Sobrecarga, 20 ms | Lecturas por segundo | 597 / 794 / 613 | 585 / 631 / 628 | 598 / 622 / 698 | 546 / 631 / 684 | 625 / 665 / 582 |

En sobrecarga fallaron 37 lecturas en total, todas con `Unavailable` y repartidas entre los cinco valores.

### Contraste con la predicción

| Predicción | ¿Se cumplió? |
|---|---|
| Sin mínimo se duplica más del doble que con 20 ms | Con un cliente, sí. **Con 8 a la vez, no**: 68 frente a 62 de cada 100 |
| De 20 a 100 ms, duplicación casi igual | Con un cliente, sí. **Con 8 a la vez, no**: baja de 62 a 21 |
| Con 80 ms, el mínimo da igual | Sí, y también con 20 ms |
| Con un almacén lento, el p99 crece con el mínimo; unos 80 ms más con 100 | Sí: 77 ms más. Solo sin retraso |
| Más presupuesto, más intentos y menos lecturas servidas | **Solo se nota con 1** en los intentos; en las lecturas, nada claro |
| Con un almacén lento, 0 es peor que 0,2, y por encima no mejora | La primera parte, sí. **La segunda no**, con 20 ms: 0,5 baja el p99 de 78 a 49 ms |
| De una en una y sin retraso, ninguna escritura supera el plazo | Sí |
| Con 80 ms, 50 MiB no llega a 40 MB/s, pero sí a 10 | **No siempre**: 4 de 20 no llegaron a 10 |
| Muchas escrituras pequeñas a la vez superan el plazo con cualquier valor | Con 80 ms, sí. **Sin retraso no ocurrió** con 10 MB/s |
| Copias solo si el almacén tarda más que el plazo | Sí |
| Recuperación: el plazo más 5–40 s | Sí: 8–12 s de más, sin retraso |
| Reparación por encima de 20 MB/s sin retraso | Sin medida directa: los 38–117 MB se copiaron en 1–2 s |

## Conclusión

- **`DTN_MIN_WRITE_MBPS` baja de 10 a 2,5.** Con 10 y nodos lejanos (80 ms), un original grande no volvió a tener 3 copias en ninguna de las 3 ejecuciones. Al repetirlo con la misma carga en la segunda máquina, tampoco. Con 5 se recuperaron las 3 copias, pero tras fallar decenas de ellas y siempre con una ronda más. Con 2,5 se recuperaron en las 6 ejecuciones de las dos máquinas, con 7 copias fallidas como mucho en las 5 en que se contaron. Bajarlo solo alarga la espera cuando un almacén se cuelga a mitad de una escritura grande, y esa espera no pasa de unos 13 s. Se elige 2,5 y no 1 porque con 1 no se gana nada en la recuperación y se espera más a un almacén que solo va lento.
- **`DTN_STORE_LOST_SECONDS`: 60 está justificado.** Con 15 o 30, un almacén apagado 40 s hace copiar en vano todo lo que guarda. Con 120 no se evita nada más en estas pruebas, y los objetos pasan el doble de tiempo con una copia menos.
- **`DTN_HEDGE_MIN_MS`: 20 está justificado.** Por debajo se duplica sin ganar latencia. Por encima, un almacén que se vuelve lento se nota el doble o más. Con retraso de red no influye.
- **`DTN_RETRY_BUDGET`: 0,2 está justificado.** Con 0,1 o menos, un almacén lento duplica el p99. Con 0,5 mejora 30 ms en un caso, que no se notan con 16 s de búfer.
- **Las escrituras pequeñas** que superan su plazo no dependen de ninguno de los cuatro valores, sino de `DTN_TIMEOUT_MIN_MS`.

## Incertidumbre restante

- **Nodos y clientes en la misma máquina.** Las medidas con muchos clientes a la vez solo se hicieron en la de 2 CPU y dependen de ella.
- **Pocas repeticiones**: una de cada caso de `DTN_STORE_LOST_SECONDS` y tres de la reparación con 80 ms, en cada máquina. Los tiempos de recuperación con 80 ms varían del simple al doble, según quepa todo en una ronda de reparación o haga falta otra; no se investigó por qué fallan algunas copias en la primera.
- **Entre las dos máquinas cambian varias cosas a la vez**: la CPU, la forma de añadir el retraso y las dos correcciones del sistema. Se comparan los valores dentro de cada máquina, no una máquina con la otra.
- **Retraso constante y sin pérdidas.** Una red real varía y pierde paquetes, y eso haría más lentas las escrituras grandes.
- **El original más grande probado en la reparación fue de 26 MB**; se admiten hasta 200 MB.
- **Cuánto tarda en volver una máquina real** que se reinicia no se midió: se supone que menos de un minuto.
