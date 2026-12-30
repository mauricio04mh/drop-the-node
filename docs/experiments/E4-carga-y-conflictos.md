# E4 · Carga, sobrecarga y operaciones en conflicto

Los experimentos anteriores rompen algo y miran qué pasa. Este mira qué pasa cuando **nada está roto, pero hay demasiado trabajo a la vez**, o cuando dos personas piden cosas que se contradicen. Se hace con los cinco nodos reales de la versión nativa, en dos máquinas: una virtual de 2 CPU y un portátil de 12. Las secciones 1 a 4 explican los resultados de la primera; la 5, los de la segunda y qué cambia.

## Resumen

| Pregunta | Respuesta |
|---|---|
| ¿Cuántas personas pueden escuchar a la vez sin cortes? | Al menos 32, con la misma pista o con pistas distintas. Lo que crece es el tiempo hasta que empieza a sonar |
| Si se pide más de lo que cabe, ¿el sistema se hunde? | No. Con seis veces más lecturas de las que caben y todos los nodos en marcha, todas terminan bien, solo que más despacio, y al bajar la carga todo vuelve a la normalidad. Sin límite de reintentos, el trabajo casi se duplica. Con dos nodos apagados falló 1 lectura de unas 259 000 |
| Si a la vez se sube y se retira la misma grabación, ¿puede reaparecer? | No ocurrió nunca: la retirada gana siempre |

Dos objetivos no se cumplieron siempre:

- Con 8 subidas a la vez, en la primera máquina, alguna copia acabó en un almacén que no era el suyo. No se perdió ninguna.
- Con 32 oyentes de la misma pista, en la segunda, un almacén sirvió algo más del 30 % de las lecturas en una de las tres repeticiones.

## Escenario

Cinco nodos (S = 5, N = 3), cada uno en su contenedor. Cada almacén atiende como mucho 8 peticiones a la vez y rechaza en el acto la siguiente, así que entre los cinco hay **40 plazas**. Los clientes usan la misma biblioteca que `dtn`, cada uno con sus conexiones, su detector de fallos y su límite de reintentos.

### Qué escenarios del curso cubre

El curso da nombre a los fallos (F) y a las cargas (W) para que los experimentos se puedan comparar. Aquí se usan estos:

| Escenario | Qué pide | Cómo se hace aquí |
|---|---|---|
| F0, línea base | Medir el sistema sin fallos, para tener con qué comparar | Un solo oyente y un solo cliente que lee |
| F16, sobrecarga | Pedir durante un rato más trabajo del que cabe; medir cuánto se sirve, cuánto se rechaza, la latencia y cuánto se tarda en volver a la normalidad | 64 y 256 lecturas a la vez para 40 plazas, y 8 subidas a la vez |
| F17, amplificación por reintentos | Repetir la misma sobrecarga sin freno y con freno, y comparar cuántos intentos cuesta cada operación | La misma carga con el límite de reintentos normal y sin él |
| F12, escrituras en conflicto | Hacer cambios contradictorios desde un estado común y ver en qué queda | Subir y retirar la misma grabación a la vez |
| W2 y W3, cargas repartida y concentrada | Que muchos clientes pidan cosas distintas, o todos la misma | 32 oyentes con 32 pistas, y 32 con una sola |

F12 pide además separar a los que escriben y reconciliarlos después. Aquí todos alcanzan los cinco almacenes. Con una partición, el diseño no deja que haya dos escrituras confirmadas que se contradigan: solo el lado con al menos 3 almacenes puede subir o retirar. Eso, y que los dos lados acaban de acuerdo al sanar la red, lo comprueba `TestAPartitionAndItsReconciliation`.

### Casos

| Caso | Carga | Escenarios | Nombre en los datos |
|---|---|---|---|
| **Oyentes, misma pista** | 1, 8 o 32 personas empiezan a la vez la misma pista de 24 s. Mientras, un cliente sube pistas y otro busca | F0, W3 | `Load/L1`, `L8`, `L32` |
| **Oyentes, pistas distintas** | Lo mismo con 8 o 32, cada una con su pista | W2 | `Load/D8`, `D32` |
| **Lectura sin pausa** | 1, 8 o 32 clientes mantienen 8 lecturas en curso cada uno durante 15 s: 8, 64 o 256 en total. Nadie escucha así; sirve para llenar los almacenes. A la vez, un oyente normal reproduce la pista | F0, F16 | `Overload/S1`, `S8`, `S32` |
| **Lectura sin pausa ni límite de reintentos** | Lo mismo, con 64 y 256 lecturas y `DTN_RETRY_BUDGET=100`, que en la práctica es no tener límite | F17 | `Overload/S8B`, `S32B` |
| **Lectura sin pausa con un nodo apagado** | 256 lecturas con el nodo que más segmentos guarda apagado. Quedan 32 plazas | F16 y F1 | `Overload/S32K` |
| **Lectura sin pausa con dos nodos apagados** | Lo mismo con los dos que más segmentos guardan. Quedan 24 plazas | F16 y F1 | `Overload/S32KK` |
| **Con retraso de red** | 32 oyentes de la misma pista, y 8 y 256 lecturas a la vez, con 20 ms más en cada respuesta de los nodos | F0, F16 | `Load/L32N`, `Overload/S1N`, `S32N` |
| **Subidas a la vez** | 8 clientes suben a la vez una pista distinta de 12 s | F16, W5 | `UploadBurst` |
| **Almacén lleno en reposo** | Las 8 plazas de un almacén se ocupan con escrituras que no avanzan, y se le pide algo más. La máquina no está cargada, así que se mide el almacén y no la CPU | F16 | `AFullStoreRefusesAtOnce` |
| **Conflictos** | Rondas en las que coinciden tres subidas de la misma grabación (dos iguales y una con otro título) y dos retiradas. Una retirada llega justo cuando una subida está escribiendo, que es el momento delicado, y la otra en cualquier momento hasta 1,5 s. En una de cada tres rondas nadie retira. Tres clientes buscan sin parar y otro escucha la pista | F12 | `ConflictingOperations` |

Los dos nodos apagados y el retraso de red solo se midieron en la segunda máquina.

## Afirmaciones bajo prueba

Una afirmación de **corrección** es algo que no puede ocurrir nunca: una sola violación es un error del sistema. Un **objetivo** es algo que el sistema intenta cumplir: si no lo consigue, hay que explicar por qué.

| Tipo | Afirmación | ¿Se cumplió? |
|---|---|---|
| Corrección | Ninguna lectura entrega datos incorrectos | Sí |
| Corrección | Un almacén nunca atiende más de 8 peticiones a la vez | Sí |
| Corrección | Una pista cuya retirada ya se confirmó no aparece en una búsqueda completa posterior | Sí |
| Corrección | Una subida que empieza después de confirmarse la retirada de su grabación no se confirma | Sí |
| Corrección | Una pista confirmada que nadie retira aparece en toda búsqueda completa posterior | Sí |
| Objetivo | Quien escucha no tiene cortes, aunque los almacenes estén saturados | Sí |
| Objetivo | Un almacén ocupado no se da por perdido ni se copian sus datos a otros | Sí |
| Objetivo | Un cliente no gasta en reintentos y duplicados más que su límite, salvo los que siguen a un rechazo o a un fallo | Sí |
| Objetivo | Con 32 oyentes, ningún almacén sirve más del 30 % de las lecturas | **No siempre** |
| Objetivo | Cada copia queda en uno de los tres almacenes que le tocan | **No siempre** |

## Configuración y evidencia

Todos los parámetros tienen su valor por defecto, salvo el límite de reintentos en los casos que lo quitan. Los valores que más influyen son `DTN_STORE_CONCURRENCY=8`, `DTN_RETRY_BUDGET=0.2`, `DTN_HEDGE_MIN_MS=20`, `DTN_TIMEOUT_MIN_MS=200` y `DTN_TIMEOUT_MAX_MS=2000`. En la primera máquina `DTN_MIN_WRITE_MBPS` valía 10; en la segunda, 2,5, que es el valor de hoy.

Para repetirlo, desde `native/`:

```bash
make load
```

Es una repetición de todos los casos, y añade una línea por caso a `tests/logs/load.jsonl`. En `E4-resultados/` están los datos de la primera máquina (`results.jsonl`) y su descripción (`environment.json`), y en `E4-resultados-segunda-maquina/`, los de la segunda. Los demás archivos de la primera carpeta son una ejecución previa de los oyentes y la lectura sin pausa, los conflictos con un diseño en el que las retiradas llegaban demasiado pronto, y las subidas con el plazo mínimo de 1 s.

Los intentos y el tiempo de un rechazo salen del registro de cada cliente. Las peticiones en curso, los rechazos y las copias de reparación los dice cada almacén. En los conflictos, cada cliente apunta cuándo empezó y terminó cada operación, y un programa busca contradicciones en la historia conjunta. Si dos operaciones coincidieron en el tiempo, acepta cualquiera de los dos órdenes.

Para saber si las pruebas detectan un sistema roto se introdujeron tres defectos, uno cada vez: una búsqueda que ignora las retiradas, una subida que no las consulta y un almacén que admite 12 peticiones en vez de 8. Las pruebas fallaron con los tres.

Las tablas dan la **mediana de tres repeticiones** y, entre paréntesis, la menor y la mayor. En las dos máquinas, los nodos y los clientes comparten la CPU.

Las predicciones se escribieron antes de medir. Las de las pistas distintas, el reparto entre almacenes, la carga sin límite de reintentos y el nodo apagado se añadieron cuando ya se conocían los resultados de los demás casos, y el almacén lleno en reposo no tuvo predicción.

## 1. ¿Cuántas personas pueden escuchar a la vez?

**Qué se esperaba.** Ningún corte: pasado el arranque, 32 oyentes piden 16 segmentos por segundo, muy por debajo de lo que admiten los almacenes. Con 32 oyentes, empezar a sonar en menos de 1 s de mediana y 3 s como mucho. Y que ningún almacén cargue con mucho más que los otros.

**Qué salió.** Las 243 reproducciones terminaron enteras y sin cortes. También terminaron todas las subidas y búsquedas que se hacían a la vez.

| Oyentes | Pistas | Tiempo hasta sonar, ms | El que más tardó, ms | Intentos por lectura | Lecturas del almacén más cargado |
|---|---|---|---|---|---|
| 1 | La misma | 88 (84–90) | 88 (84–90) | 1,0 | 27 % |
| 8 | La misma | 493 (420–514) | 559 (555–571) | 1,9 | 26 % |
| 8 | Distintas | 515 (478–520) | 559 (547–566) | 1,8 | 22 % |
| 32 | La misma | 1746 (1652–1839) | 2119 (1874–2213) | 2,0 | 24 % |
| 32 | Distintas | 1979 (1286–1996) | 2210 (1484–2291) | 2,4 | 22 % |

**Qué significa.**

- **Una pista muy pedida no satura a tres almacenes.** Cada segmento tiene sus propios tres almacenes, y el cliente elige el que menos peticiones suyas tiene. Con un reparto perfecto cada almacén serviría el 20 % de las lecturas; con 32 personas en la misma pista, el más cargado sirvió el 24 %, casi lo mismo que con 32 pistas. En el prototipo, E2 supuso lo contrario a partir de la colocación, pero no midió cómo se repartía la carga.
- **Empezar a sonar costó más de lo previsto:** 1,7 s en vez de menos de 1. Los 32 clientes arrancan a la vez y cada uno pide 8 segmentos de golpe, con solo 2 CPU para todo.
- **El límite de reintentos no frena a muchos clientes que empiezan a la vez.** Cada cliente puede gastar siempre 10 intentos de más cada 10 s, y al arrancar solo hace unas 15 lecturas. Por eso los almacenes reciben alrededor de 2 intentos por lectura.

## 2. ¿Qué pasa si se pide más de lo que cabe?

**Qué se esperaba.** Que con 256 lecturas a la vez fallara menos del 1 %, que se sirviera al menos el 70 % que con 64, y que a los 5 s de parar la latencia fuera casi la normal. Sin límite de reintentos, más intentos por lectura.

**Qué salió.**

| Lecturas a la vez | Servidas por segundo | Latencia mediana, ms | p95, ms | p99, ms | Peticiones rechazadas | Almacenes sospechosos por plazo vencido | Lecturas fallidas |
|---|---|---|---|---|---|---|---|
| 8 | 1572 (1362–1596) | 4 | 11 | 16 | 0 % | 0 | 0 |
| 64 | 1934 (1711–2179) | 27 | 77 | 116 | 12 % | 0 | 0 |
| 256 | 1552 (1543–1987) | 103 | 415 | 750 | 40 % | 268 (114–349) | 0 |
| 256, con un nodo apagado | 1750 (1367–1775) | 90 | 396 | 872 | 37 % | 150 (135–222) | 1 de 76 881 |
| 8, después de las 256 | 1617 (1435–1636) | 4 | 11 | 17 | 0 % | 0 | 0 |

El porcentaje de rechazadas es sobre todos los intentos de los clientes. El oyente que reproducía a la vez no tuvo cortes en ninguna de las 18 ejecuciones, no hubo ningún dato incorrecto y ningún almacén tuvo más de 8 peticiones en curso.

**La misma carga, con y sin límite de reintentos:**

| Lecturas a la vez | Intentos por lectura, con límite | Sin límite | Servidas por segundo, con límite | Sin límite |
|---|---|---|---|---|
| 64 | 1,21 (1,21–1,21) | 1,51 (1,50–1,52) | 1934 (1711–2179) | 1506 (1372–1726) |
| 256 | 1,70 (1,63–1,73) | 3,33 (3,08–3,79) | 1552 (1543–1987) | 1165 (917–1323) |

**Cuánto tarda un rechazo:** 0,27 ms si el almacén está lleno pero la máquina está en reposo, menos que los 0,76 ms de servir un segmento. Con 256 lecturas a la vez, el cliente lo ve llegar a los 62 ms. Se esperaban menos de 50.

**Qué significa.**

- **La sobrecarga se nota en la espera, no en los errores.** Un almacén lleno lo dice en el acto, y el cliente prueba con otra copia o espera un poco. No hay colas que vaciar, y por eso la recuperación es inmediata.
- **El límite de reintentos hace su trabajo.** Con 256 lecturas, sin él se envía casi el doble de peticiones y se sirve alrededor de un 25 % menos. Con él, casi todos los intentos de más son los que siguen a un rechazo, que ya van espaciados. Sin ellos la lectura fallaría.
- **Los 62 ms del rechazo no los gasta el almacén,** que decide en 0,27. Son la espera por una CPU que comparten 5 nodos y 32 clientes.
- **Sospechar no es dar por perdido.** Los clientes sospecharon de almacenes que solo estaban ocupados y los evitaron un rato, pero no se copió ni un objeto. Para eso, los demás almacenes tienen que dejar de recibir respuesta durante `DTN_STORE_LOST_SECONDS`.

## 3. ¿Y si lo que se acumula son subidas?

**Qué se esperaba.** Que las 8 subidas terminaran, con las tres copias de cada objeto en sus almacenes.

**Qué salió.** Se confirmaron las 64 subidas de 8 repeticiones, y cada objeto tuvo sus tres copias. Pero en 3 repeticiones, 1 o 2 de los 73 objetos tenían una copia **fuera de su sitio**.

**Qué significa.** La causa no son los rechazos: un almacén lleno se reintenta en su sitio. Es el **plazo de escritura**. Con 8 subidas a la vez, algunas escrituras tardaron más de lo permitido, el cliente sospechó del almacén y escribió la copia en el siguiente. No se pierde nada, pero quien lea ese objeto puede preguntar antes a un almacén que no lo tiene. Con un plazo mínimo de 1 s en vez de 0,2 no ocurrió en 5 repeticiones. El ajuste de estos plazos se estudia en [E5](E5-ajuste-de-plazos.md).

## 4. ¿Puede reaparecer algo retirado?

Un ejemplo de lo que se busca. Ana empieza a subir una grabación y pregunta si está retirada: le dicen que no. Mientras envía los segmentos, Luis la retira y se le confirma. Después termina la subida de Ana. ¿Se ve la pista?

**Qué se esperaba.** Ninguna violación. Unas subidas terminarían bien y otras con `Conflict`, según cuándo preguntaran, y en los dos casos la pista no se vería. Quien ya la estaba escuchando terminaría sin cortes.

**Qué salió,** sumando tres repeticiones de 12 rondas:

| Medida | Resultado |
|---|---|
| Operaciones comprobadas | 25 274 búsquedas, 180 subidas, 48 retiradas y 72 reproducciones |
| Violaciones | **0** |
| Subidas que coincidieron con una retirada | 37 confirmadas y 35 con `Conflict` |
| Subidas confirmadas mientras se retiraba su grabación, como la de Ana | 25; ninguna de esas pistas se veía después |
| Objetos con un número de copias incorrecto | 0 |
| Tiempo máximo hasta que los cinco almacenes tienen la retirada | 22 ms desde el final de la ronda |

**Qué significa.** A Ana se le confirma la subida, y es verdad: sus objetos están guardados. Pero la pista no se ve, porque quien busca descarta todo lo que tiene una retirada. El orden en que llegan las dos operaciones no importa: una retirada nunca se borra ni se deshace, así que el resultado final es siempre el mismo.

## 5. ¿Cambia algo en otra máquina?

Se repitió todo tres veces en un portátil de 12 CPU, con los casos nuevos y 40 rondas de conflictos por repetición en lugar de 12. No hubo ningún dato incorrecto, ningún corte en las 339 reproducciones del primer apartado ni en las 27 que sonaban durante la sobrecarga, y ningún almacén pasó de 8 peticiones a la vez.

**Oyentes:**

| Oyentes | Pistas | Tiempo hasta sonar, ms | El que más tardó, ms | Intentos por lectura | Lecturas del almacén más cargado |
|---|---|---|---|---|---|
| 1 | La misma | 40 (37–60) | 40 (37–60) | 1,0 | 33 % |
| 8 | La misma | 110 (92–115) | 123 (110–124) | 1,3 | 26 % |
| 8 | Distintas | 113 (98–121) | 138 (108–146) | 1,0 | 24 % |
| 32 | La misma | 346 (334–350) | 449 (420–501) | 1,5 | 29 % (27–30) |
| 32 | Distintas | 336 (323–339) | 446 (407–504) | 1,4 | 22 % |
| 32, con 20 ms de retraso | La misma | 376 (350–389) | 441 (400–502) | 1,1 | 27 % (26–32) |

**Lectura sin pausa.** Ninguna lectura falló, salvo la que se indica:

| Lecturas a la vez | Servidas por segundo | Latencia mediana, ms | p95, ms | p99, ms | Peticiones rechazadas | Intentos por lectura |
|---|---|---|---|---|---|---|
| 8 | 5264 (5187–5297) | 1 | 3 | 3 | 0 % | 1,00 |
| 64 | 6034 (5995–6148) | 7 | 25 | 36 | 13 % | 1,20 |
| 256 | 5805 (5707–5877) | 20 | 122 | 313 | 35 % | 1,55 |
| 64, sin límite de reintentos | 5936 (5875–6029) | 8 | 25 | 34 | 14 % | 1,25 |
| 256, sin límite de reintentos | 4592 (4464–4606) | 32 | 115 | 412 | 53 % | 2,82 |
| 256, con un nodo apagado | 5615 (5561–5659) | 18 | 143 | 368 | 33 % | 1,65 |
| 256, con dos nodos apagados | 5406 (5290–5542); falló 1 de unas 259 000 | 12 | 165 | 463 | 26 % | 1,72 |
| 8, con 20 ms de retraso | 353 (352–354) | 23 | 24 | 25 | 0 % | 1,07 |
| 256, con 20 ms de retraso | 5992 (5882–6111) | 28 | 96 | 158 | 20 % | 1,25 |

**Lo demás:**

| Medida | Primera máquina | Segunda máquina |
|---|---|---|
| Un rechazo con el almacén lleno y la máquina en reposo | 0,27 ms | 0,24 ms |
| Un rechazo con 256 lecturas a la vez | 62 ms | 11 ms |
| Copias fuera de su sitio con 8 subidas a la vez | En 3 de 8 repeticiones | En ninguna de 3 |
| Violaciones en los conflictos | 0, en 36 rondas | 0, en 120 rondas: 86 497 búsquedas, 600 subidas, 162 retiradas y 240 reproducciones |
| Subidas confirmadas mientras se retiraba su grabación | 25; ninguna visible después | 74; ninguna visible después |

### Los casos nuevos frente a su predicción

| Caso | Predicción, escrita antes de medir | ¿Se cumplió? |
|---|---|---|
| 256 lecturas con dos nodos apagados | Sin datos incorrectos ni cortes, y menos del 1 % de lecturas fallidas | Sí: 1 lectura con `Unavailable` |
| El mismo | Más rechazos que con un nodo apagado | **No:** 26 % frente a 33 % |
| 32 oyentes con 20 ms de retraso | Sin cortes, y tardan más en empezar a sonar | Sí, pero solo unos 30 ms más de mediana |
| 8 y 256 lecturas con 20 ms de retraso | Con 8, menos de 400 por segundo. Con 256, ninguna falla | Sí |
| Conflictos, 40 rondas por repetición | 0 violaciones | Sí |

**Qué significa.**

- **La forma es la misma.** Con más CPU se sirve entre tres y cuatro veces más y se empieza a sonar unas cinco veces antes, pero nada de lo que no puede ocurrir ocurre, y al bajar la carga la latencia vuelve a la normal. Que en la primera máquina 32 oyentes tardaran 1,7 s en empezar a sonar se debía a la falta de CPU.
- **El límite de reintentos se nota en la sobrecarga fuerte.** Con 256 lecturas, sin él se envían 1,8 veces las peticiones que con él y se sirve un 21 % menos. Con 64, en esta máquina, casi no hay diferencia.
- **Con dos nodos apagados hay menos rechazos porque parte del trabajo se va a otro sitio.** Cuando las copias que quedan están ocupadas, el cliente sigue preguntando al resto de almacenes, por si hubieran recibido una copia mientras otro estaba caído. Alrededor de un 16 % de los intentos fueron a un almacén que no tenía el objeto y lo dijo. Es trabajo de más, pero el cliente no puede saberlo sin preguntar.
- **Con una sola pista, el reparto depende de qué pista sea.** Una pista de 24 s tiene solo 15 objetos, y cuántos prefieren cada almacén es cuestión de suerte. En una repetición, uno sirvió el 30,2 % sin retraso y el 31,5 % con él, por encima del 30 % fijado. En una ejecución posterior de las mismas pruebas, fuera de las tres repeticiones, volvió a salir el 31,5 % con retraso. Sigue lejos de que tres almacenes carguen con todo.

**Una comprobación de la prueba estaba incompleta.** El caso de los dos nodos apagados salió como fallido las tres veces: contaba más intentos de los permitidos. La cuenta admitía los que siguen a un rechazo o a un plazo vencido, pero no los que siguen a un «no lo tengo», que el diseño también permite. Con ellos sumados, los datos de las tres repeticiones quedan dentro del límite: unos 62 000 intentos de más, de los 80 000 permitidos. La prueba está corregida; el sistema no se cambió.

## Conclusión

Con más trabajo del que cabe, el sistema se vuelve lento, pero no da datos incorrectos, no deja sin servicio a quien escucha y se recupera en cuanto baja la carga. Lo consigue con dos mecanismos: el almacén rechaza en el acto en vez de encolar, y el cliente limita cuántas veces insiste. Las operaciones que se contradicen terminan siempre igual, sea cual sea su orden.

Las dos máquinas coinciden en todo eso, y difieren en la velocidad.

No siempre se cumplió que cada copia quede en su sitio cuando hay muchas subidas a la vez, por el plazo de escritura y no por la saturación. En la segunda máquina no volvió a ocurrir, pero cambiaron a la vez la CPU y ese plazo, así que no se puede decir cuál de los dos lo evitó. Tampoco se cumplió siempre el reparto entre almacenes cuando todos escuchan la misma pista.

## Incertidumbre

Para cada límite: qué no se sabe y por qué se acepta.

- **Una sola máquina física cada vez.** Los cinco nodos y todos los clientes comparten CPU, disco y alimentación. Las lecturas por segundo son el límite de cada máquina, no el del diseño. Lo que dice algo del diseño es la forma: si falla algo, cuántos intentos cuesta una lectura y si se recupera.
- **Todos los clientes en un mismo proceso.** Cada uno tiene sus conexiones, su detector y su límite de reintentos, pero comparten memoria y planificador. Con 32 procesos, los clientes habrían competido todavía más con los nodos por la CPU. Con un proceso por cliente solo se ha probado hasta 8, en el prototipo (E2).
- **Los conflictos no se prueban en todos los órdenes posibles.** Que no aparezca ninguna violación no demuestra que sea imposible. Lo que lo impide es el diseño: retirar solo añade una marca que no se borra, y toda búsqueda completa la tiene en cuenta. La prueba busca errores al programarlo.
- **Tres repeticiones.** Bastan para ver el orden de magnitud, no para afinar percentiles. Por eso las tablas dan también la menor y la mayor.
- **Un retraso de red constante.** Se probó con 20 ms fijos y sin pérdidas. Una red real varía, y los plazos adaptativos tendrían más trabajo.
