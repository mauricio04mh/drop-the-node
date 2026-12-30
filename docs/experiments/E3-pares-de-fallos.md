# E3 · Todos los pares de fallos

Comprueba el objetivo de tolerancia de [`decisions.md`](../decisions.md) («Modelo de fallos»): con **dos componentes caídos a la vez**, el cliente sigue funcionando y el sistema recupera solo sus tres copias.

Las predicciones se escribieron **antes** de ejecutar cada parte.

## Qué se provoca

Cinco nodos (S = 5, N = 3), cada uno en su contenedor, y cinco tipos de fallo:

| Fallo | Qué representa | ¿Vuelve solo? |
|---|---|---|
| `crash` | Muere el proceso del almacén; el nodo sigue | Sí, lo arranca su supervisor |
| `kill` | Se apaga el nodo entero | No |
| `freeze` | El almacén se cuelga: acepta conexiones y no responde | No |
| `lose-disk` | El nodo vuelve con el disco vacío | Sí, pero sin datos |
| `isolate` | La red deja al nodo solo, sin los demás ni el cliente | No |

**Los 15 pares.** Cada tipo combinado con los demás y consigo mismo, más un control sin fallos. Los dos fallos caen siempre en **dos almacenes que guardan el mismo segmento**, uno que todavía no ha sonado: es el peor caso, porque de él queda una sola copia accesible.

**Cuatro casos más**, para lo que los pares dejan fuera:

| Caso | Fallos | Qué cambia | Repeticiones |
|---|---|---|---|
| A. Plazos por defecto | `kill` + `kill`, `freeze` + `isolate`, `kill` + `lose-disk` | Ningún parámetro se cambia | 3 de cada par |
| B. Más datos | `kill` + `kill` | Unos 50, 500 y 2000 objetos | 3 de cada tamaño |
| C. Fallo durante la reparación | `kill`, y otro `kill` del almacén que está copiando lo perdido | Unos 2000 objetos | 5 |
| D. Red mala | `kill`, y otro nodo con 400 ± 100 ms de retraso (D1) o un 10 % de paquetes perdidos (D2) | Un almacén vivo, pero mal comunicado | 3 de cada uno, y 5 más de D1 |

## Con qué carga

Tres clientes a la vez, desde antes del primer fallo: uno reproduce una pista de 60 s (120 en A), otro sube pistas sin parar y otro busca sin parar. Con los fallos ya provocados empieza además una **segunda reproducción**, porque arrancar con dos almacenes caídos no es lo mismo que seguir sonando.

## Qué se comprueba

1. **Servicio.** Las dos reproducciones terminan sin cortes, y ninguna subida ni búsqueda falla.
2. **Recuperación.** Todo lo confirmado antes del fallo vuelve a tener 3 copias, sin que nadie intervenga y con los fallos todavía presentes.
3. **Vuelta.** Al deshacer los fallos, los cinco almacenes responden y nada confirmado tiene menos de 3 copias. En A–D, además, se lee cada copia y se comprueba su hash.

## Configuración

En los pares y en B, C y D, plazos cortos para no esperar minutos en cada uno: `DTN_STORE_LOST_SECONDS=5`, `DTN_REPAIR_INTERVAL_SECONDS=3`, `DTN_PROBE_INTERVAL_SECONDS=1` y `DTN_GC_GRACE_SECONDS=20`. En A, los de verdad: 60, 30 y 5 s.

Dos máquinas: una virtual de 2 CPU, donde se ejecutó una ronda de los pares, y un portátil de 12 CPU, donde se ejecutaron tres rondas y todos los casos A–D.

## Resultado de los 15 pares

**Los 15 pares cumplen las tres comprobaciones en las cuatro rondas**: 0 cortes en todas las reproducciones y ninguna subida ni búsqueda fallida.

La tabla dice cuántos segundos pasan desde el segundo fallo hasta que todo vuelve a tener 3 copias, y lo que tardó la orden más lenta de los clientes en cualquiera de las rondas:

| Par | 2 CPU | 12 CPU, tres rondas | Subida más lenta | Búsqueda más lenta |
|---|---|---|---|---|
| Control, sin fallos | — | — | 0,3 s | 0,1 s |
| `crash` + `crash` | 0,3 | 0,3 · 0,3 · 0,1 | 0,3 s | 0,1 s |
| `crash` + `lose-disk` | 2,0 | 1,6 · 3,2 · 1,8 | 1,1 s | 1,1 s |
| `lose-disk` + `lose-disk` | 1,8 | 2,0 · 3,2 · 1,9 | 1,5 s | 1,1 s |
| `crash` + `kill` | 10,4 | 9,5 · 10,3 · 11,2 | 2,1 s | 2,0 s |
| `crash` + `freeze` | 12,6 | 12,4 · 11,5 · 10,6 | 2,1 s | 2,0 s |
| `crash` + `isolate` | 10,2 | 10,1 · 9,4 · 10,0 | 2,5 s | 2,0 s |
| `kill` + `kill` | 9,2 | 9,6 · 9,9 · 10,2 | 2,1 s | 2,2 s |
| `kill` + `freeze` | 11,9 | 11,8 · 12,0 · 11,8 | 2,1 s | 2,2 s |
| `kill` + `lose-disk` | 9,1 | 10,1 · 9,9 · 9,9 | 2,1 s | 2,0 s |
| `kill` + `isolate` | 9,7 | 9,4 · 9,2 · 9,4 | 2,5 s | 2,0 s |
| `freeze` + `freeze` | 12,6 | 12,6 · 12,4 · 12,4 | 2,1 s | 2,2 s |
| `freeze` + `lose-disk` | 11,5 | 11,4 · 10,7 · 10,6 | 2,1 s | 2,0 s |
| `freeze` + `isolate` | 11,4 | 10,0 · 11,5 · 11,7 | 2,4 s | 2,0 s |
| `lose-disk` + `isolate` | 10,1 | 10,5 · 10,4 · 9,3 | 2,1 s | 2,0 s |
| `isolate` + `isolate` | 9,7 | 9,2 · 10,0 · 9,6 | 2,5 s | 2,2 s |

Los pares se separan en dos grupos:

- **Los que vuelven solos** (`crash` y `lose-disk`) se recuperan en 3 s o menos. El almacén responde enseguida, así que no hay que esperar a darlo por perdido.
- **Los que no vuelven** (`kill`, `freeze` e `isolate`) tardan entre 9 y 13 s. Casi todo es la espera antes de dar al almacén por perdido, no la copia. Por eso las dos máquinas dan tiempos parecidos.

Las órdenes lentas, de unos 2 s, tienen otra causa: cada orden `dtn` es un proceso nuevo, que espera a los almacenes que no contestan.

| Predicción | Resultado |
|---|---|
| 0 cortes: hay 16 s de audio por delante y leer de otra réplica cuesta como mucho unos 2 s | Se cumple |
| Ninguna subida ni búsqueda falla, pero son de unos 2 s si un almacén no contesta | Se cumple: hasta 2,5 y 2,2 s |
| Entre 5 y 15 s con `kill`, `freeze` o `isolate` | Se cumple: entre 9,1 y 12,6 s |
| Menos de 2 s solo con `crash` | Se cumple: 0,3 s o menos |
| Menos de 5 s con `lose-disk` y sin fallos que duren | Se cumple: hasta 3,2 s |

**Control negativo.** Para saber que la prueba detecta un fallo real, se repitió `kill` + `kill` apagando además el tercer almacén del segmento, lo que supera las dos caídas que se toleran. La prueba falla, como debe: las subidas terminan con `Unavailable`, las búsquedas dicen que están incompletas y no vuelven las 3 copias.

## Resultado de los casos nuevos

En todas las ejecuciones, también en la que no se recuperó a tiempo: **0 cortes, ninguna operación fallida y ninguna copia dañada**.

| Caso | Predicción | Hasta las 3 copias | ¿Se cumple? |
|---|---|---|---|
| A. `kill` + `kill` | 60–77 s | 71,5 · 71,0 · 71,8 s | Sí |
| A. `freeze` + `isolate` | 60–77 s | 71,3 · 71,5 · 71,1 s | Sí |
| A. `kill` + `lose-disk` | 60–77 s, como los otros | 67,5 · 67,6 · 68,8 s | Sí, aunque 2–4 s antes que los otros |
| B. 50 objetos | 5–15 s | 9,4 · 9,3 · 9,3 s | Sí |
| B. 500 objetos | 7–19 s | 10,2 · 9,8 · 10,5 s | Sí |
| B. 2000 objetos | 14–32 s | 13,3 · 12,8 · 14,1 s | Mejor de lo previsto |
| C. Fallo durante la reparación | 10–25 s | 10,4 · 10,3 · 11,1 · 10,9 · 11,9 s | Sí |
| D1. Red lenta | 10–35 s | **más de 90** · 50,7 · 84,3 s | **No**; corregido después |
| D2. Red con pérdidas | 5–18 s | 9,5 · 10,7 · 9,9 s | Sí |

- **A. Con los plazos de verdad,** la recuperación tarda poco más de un minuto, de los que 60 s son la espera antes de dar un almacén por perdido. El objetivo de `decisions.md` son 120 s.
- **B. Con 40 veces más datos, solo tarda 1,5 veces más,** porque lo que crece es la copia (de 1–3 s a 5–6 s), no la espera. La predicción usaba el ritmo de copia de la máquina de 2 CPU.
- **C. Si muere el almacén que está reparando, sigue otro.** Al morir le quedaba por hacer alrededor del 90 % de sus copias.

### D1: lo que se encontró con la red lenta

Las copias que envía el almacén lento suelen tardar más de su plazo, de unos 2 s: el registro las muestra fallando ronda tras ronda. Pero ese almacén responde a los demás, así que **nadie lo da por perdido, y nadie hacía las copias que le tocaban**. No se perdió nada: a los 90 s quedaban 2 objetos de 54 con una copia menos.

Se corrigió: si un objeto sigue incompleto después de dos periodos de reparación, lo copia el siguiente almacén que lo tiene ([`decisions.md`](../decisions.md), «Cómo se recupera la redundancia perdida»). Con esa corrección se repitió D1 cinco veces:

| | Hasta las 3 copias | Cortes |
|---|---|---|
| Antes | más de 90 · 50,7 · 84,3 s | 0 |
| Con la corrección | 22,1 · 23,4 · 22,7 · 21,0 · 19,7 s | 0 |

Se había previsto, antes de repetirlo, entre 12 y 30 s. El almacén lento sigue fallando sus copias; la diferencia es que ahora las hace otro.

## Conclusión

Con dos componentes caídos a la vez, en cualquiera de las combinaciones, el cliente conserva el servicio y el sistema recupera solo sus tres copias. El coste es la **lentitud**: mientras un almacén no contesta, cada orden `dtn` espera unos 2 s, y en el mismo tiempo se completan unas 30 subidas en vez de unas 85. Una canción que empieza con los fallos ya presentes tarda unos 1,9 s en sonar, frente a 0,1 s.

## Incertidumbre restante

- **Una sola máquina física.** Los cinco nodos comparten procesador, disco y reloj. No se ha probado con nodos en máquinas distintas.
- **Los fallos no son simultáneos al milisegundo:** se provocan uno detrás de otro, en 0,2–1,7 s.
- **Los tiempos de A varían muy poco.** Es probable que el fallo caiga siempre en el mismo punto entre dos sondeos, y que las repeticiones no recorran todo el margen previsto.
- **El retraso de D1 es más duro que un retraso fijo.** Al variar ± 100 ms, los paquetes llegan desordenados y TCP reduce la velocidad.
- **Otros programas en marcha** en el portátil durante las medidas. Están en `environment.json`.

## Cómo se repite

Desde `native/`:

```bash
make pairs            # una ronda de los 15 pares, unos 20 minutos
make pairs-defaults   # A
make pairs-catalogue  # B
make pairs-repair     # C
make pairs-network    # D
```

`ROUNDS=1` hace una sola repetición de cada caso, y `CASE` elige uno: `make pairs-network CASE=/network/kill.slow`.

Los datos en bruto están en [`E3-resultados/`](E3-resultados/) (2 CPU) y en [`E3-resultados-segunda-maquina/`](E3-resultados-segunda-maquina/) (12 CPU), con la configuración de la máquina en `environment.json`.
